//go:build windows

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/windows/registry"
)

const layersKey = `Software\Microsoft\Windows NT\CurrentVersion\AppCompatFlags\Layers`

func setWindows8Compatibility(exePath string, currentUser bool) error {
	fullPath, err := filepath.Abs(exePath)
	if err != nil {
		return err
	}

	root := registry.LOCAL_MACHINE
	scope := "all users"

	if currentUser {
		root = registry.CURRENT_USER
		scope = "current user"
	}

	var access uint32 = registry.SET_VALUE | registry.WOW64_64KEY

	key, _, err := registry.CreateKey(root, layersKey, access)
	if err != nil {
		return fmt.Errorf("failed to open registry key for %s: %w", scope, err)
	}
	defer key.Close()

	return key.SetStringValue(fullPath, "~ WIN8RTM")
}

func scanForGameExe(root string, targetName string, workers int) (<-chan string, <-chan error) {
	matches := make(chan string, workers*2)
	errs := make(chan error, workers*2)

	sem := make(chan struct{}, workers)

	var wg sync.WaitGroup

	var walkDir func(string)

	walkDir = func(dir string) {
		defer wg.Done()

		sem <- struct{}{}
		entries, err := os.ReadDir(dir)
		<-sem

		if err != nil {
			errs <- fmt.Errorf("failed to read %q: %w", dir, err)
			return
		}

		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())

			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}

			if entry.IsDir() {
				wg.Add(1)
				go walkDir(path)
				continue
			}

			if strings.EqualFold(entry.Name(), targetName) {
				matches <- path
			}
		}
	}

	wg.Add(1)
	go walkDir(root)

	go func() {
		wg.Wait()
		close(matches)
		close(errs)
	}()

	return matches, errs
}

func main() {
	var root string
	var targetName string
	var currentUser bool
	var workers int
	var dryRun bool

	flag.StringVar(&root, "root", ".", "directory to scan")
	flag.StringVar(&targetName, "name", "Game.exe", "executable filename to search for")
	flag.BoolVar(&currentUser, "current-user", false, "write compatibility settings only for the current user")
	flag.IntVar(&workers, "workers", runtime.NumCPU()*4, "number of concurrent directory scanner workers")
	flag.BoolVar(&dryRun, "dry-run", false, "print matches without modifying the registry")
	flag.Parse()

	if workers < 1 {
		workers = 1
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		fmt.Println("Failed to resolve root path:", err)
		os.Exit(1)
	}

	fmt.Println("Scanning:", absRoot)
	fmt.Println("Looking for:", targetName)

	if currentUser {
		fmt.Println("Mode: current user only")
	} else {
		fmt.Println("Mode: all users / HKLM")
		fmt.Println("Note: this requires running as Administrator.")
	}

	matches, errs := scanForGameExe(absRoot, targetName, workers)

	var found atomic.Int64
	var failed atomic.Int64

	var applyWG sync.WaitGroup
	applyJobs := make(chan string, workers*2)

	for i := 0; i < workers; i++ {
		applyWG.Add(1)

		go func() {
			defer applyWG.Done()

			for exePath := range applyJobs {
				found.Add(1)

				if dryRun {
					fmt.Println("[dry-run] Found:", exePath)
					continue
				}

				err := setWindows8Compatibility(exePath, currentUser)
				if err != nil {
					failed.Add(1)
					fmt.Println("[failed]", exePath, "=>", err)
					continue
				}

				fmt.Println("[ok]", exePath)
			}
		}()
	}

	for match := range matches {
		applyJobs <- match
	}

	close(applyJobs)
	applyWG.Wait()

	for err := range errs {
		fmt.Println("[scan warning]", err)
	}

	fmt.Println()
	fmt.Println("Done.")
	fmt.Println("Found:", found.Load())
	fmt.Println("Failed:", failed.Load())
}