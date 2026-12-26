package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "--capture-tee" {
		os.Exit(drain(os.Args[2]))
	}
	if err := launch(); err != nil {
		fmt.Fprintf(os.Stderr, "capture: %v\n", err)
		os.Exit(125)
	}
}

func record(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func launch() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	phase := filepath.Dir(filepath.Dir(executable))
	stem := filepath.Join(phase, fmt.Sprintf("program-%d", os.Getpid()))
	log, err := os.OpenFile(stem+".log", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	tee := exec.Command(executable, "--capture-tee", stem)
	tee.Stdin, tee.Stdout, tee.Stderr = reader, os.Stdout, os.Stderr
	tee.ExtraFiles = []*os.File{log}
	tee.Env = os.Environ()
	if err := tee.Start(); err != nil {
		return err
	}
	_ = reader.Close()
	_ = log.Close()
	environment := os.Environ()
	names := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		names = append(names, name)
	}
	digest := sha256.Sum256([]byte(strings.Join(environment, "\x00") + "\x00"))
	if err := record(stem+".json", map[string]any{
		"pid": os.Getpid(), "ppid": os.Getppid(), "pgid": syscall.Getpgrp(),
		"argv": os.Args, "executable": executable + ".real", "tee_pid": tee.Process.Pid,
		"environment_names": names, "environment_sha256": hex.EncodeToString(digest[:]),
		"environment_values": "not recorded: fixture configuration and token-file paths",
		"real_program_exit_status": "unknown: unchanged cmdtest owns waitpid",
	}); err != nil {
		_ = writer.Close()
		return err
	}
	if err := syscall.Dup2(int(writer.Fd()), 1); err != nil {
		_ = writer.Close()
		return err
	}
	if err := syscall.Dup2(int(writer.Fd()), 2); err != nil {
		_ = writer.Close()
		return err
	}
	_ = writer.Close()
	return syscall.Exec(executable+".real", os.Args, environment)
}

func drain(stem string) int {
	log := os.NewFile(3, "program log")
	count, err := io.Copy(io.MultiWriter(log, os.Stdout), os.Stdin)
	if closeErr := log.Close(); err == nil {
		err = closeErr
	}
	failure := ""
	status := 0
	if err != nil {
		failure, status = err.Error(), 1
	}
	if err := record(stem+".capture.json", map[string]any{
		"tee_pid": os.Getpid(), "bytes": count, "eof": err == nil,
		"error": failure, "exit_status": status,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "capture: record the tee result: %v\n", err)
		return 1
	}
	return status
}
