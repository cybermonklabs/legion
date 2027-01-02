package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/cipherclient"
)

func readTrimmed(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return strings.TrimSpace(string(data)), nil
}

const podTokenSetting = "--pod-token-file"

func readPodToken(path string) (string, error) {
	return cipherclient.ReadPodToken(path, podTokenSetting)
}

func writeFileAtomic(path string, data []byte) error {
	return cipherclient.WriteFileAtomic(path, data)
}
