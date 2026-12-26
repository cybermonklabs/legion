package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func (c *checker) captureOwnership(database string, ch *child, w watched) (path string, err error) {
	directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory == "" {
		directory = c.scratch
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return "", fmt.Errorf("make the live ownership evidence directory: %w", err)
	}
	path = filepath.Join(directory, c.server.nextName("ownership")+".json")
	ledgerPath := path + ".ledger"
	ledger, err := os.OpenFile(ledgerPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return path, fmt.Errorf("create the live ownership ledger capture: %w", err)
	}
	info, statErr := ch.ledger.Stat()
	var copyErr error
	if statErr == nil {
		_, copyErr = io.Copy(ledger, io.NewSectionReader(ch.ledger, 0, info.Size()))
	}
	if err := errors.Join(statErr, copyErr, ledger.Close()); err != nil {
		return path, fmt.Errorf("retain the completed child's ownership ledger: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return path, fmt.Errorf("create the live ownership evidence capture: %w", err)
	}
	observationError := ""
	if w.observe != nil {
		observationError = w.observe.Error()
	}
	encodeErr := json.NewEncoder(file).Encode(struct {
		Format           string                `json:"format"`
		Origin           string                `json:"origin"`
		Database         string                `json:"database"`
		PostgreSQL       string                `json:"postgresql"`
		Run              string                `json:"run"`
		Child            string                `json:"child"`
		Ledger           string                `json:"ledger"`
		LedgerBytes      int64                 `json:"ledger_bytes"`
		ObservationError string                `json:"observation_error,omitempty"`
		Reads            []qualifiedRead       `json:"reads"`
		Contention       []qualifiedContention `json:"contention"`
	}{
		Format: "dispatch-migration-locks/ownership-v1", Origin: "live independently bracketed reads",
		Database: database, PostgreSQL: c.server.version, Run: ch.run.Label, Child: ch.run.Application,
		Ledger: filepath.Base(ledgerPath), LedgerBytes: info.Size(), ObservationError: observationError,
		Reads: w.reads, Contention: w.contentionReads,
	})
	if err := errors.Join(encodeErr, file.Close()); err != nil {
		return path, fmt.Errorf("retain the live ownership evidence: %w", err)
	}
	return path, nil
}
