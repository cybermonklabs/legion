//go:build !unix

package main

import "os"

func readTrustSource(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func openNoWait(path string) (*os.File, bool, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, false, 0, err
	}
	return f, info.Mode().IsRegular(), info.Size(), nil
}

func openDirNoWait(dir string) (*os.File, error) {
	return os.Open(dir)
}
