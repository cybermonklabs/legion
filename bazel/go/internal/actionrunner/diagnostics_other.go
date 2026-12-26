//go:build !linux

package main

import "os"

func openDiagnosticRoot(string) (*os.File, error) {
	return nil, errFilesystemUnavailable
}

func openDiagnosticEntry(*os.File, string) (*os.File, error) {
	return nil, errFilesystemUnavailable
}

func openDiagnosticDirectory(*os.File) (*os.File, error) {
	return nil, errFilesystemUnavailable
}

func readDiagnosticMetadata(*os.File) (diagnosticMetadata, error) {
	return diagnosticMetadata{}, errFilesystemUnavailable
}

func readFilesystem(*os.File) (filesystemReading, error) {
	return filesystemReading{}, errFilesystemUnavailable
}
