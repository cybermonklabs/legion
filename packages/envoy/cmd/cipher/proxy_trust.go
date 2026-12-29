package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func proxyRootsTrusted(environ []string, caPEM string, system func() *x509.CertPool) bool {
	if !proxyClientsReadTheStore(environ) || envHas(environ, "SSL_CERT_DIR") {
		return false
	}
	roots := proxyRoots(caPEM)
	if len(roots) == 0 || !poolTrustsEvery(system(), roots) || !wgetTrusts(environ, roots) {
		return false
	}
	named := make([]string, 0, len(airlockBundleVars))
	for _, key := range airlockBundleVars {
		named = append(named, envValue(environ, key))
	}
	slices.Sort(named)
	for _, path := range slices.Compact(named) {
		data, err := readRegularFile(path)
		if err != nil {
			return false
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(data)
		if !poolTrustsEvery(pool, roots) {
			return false
		}
	}
	return true
}

func proxyClientsReadTheStore(environ []string) bool {
	for _, key := range airlockBundleVars {
		if !filepath.IsAbs(envValue(environ, key)) {
			return false
		}
	}
	switch strings.ToLower(envValue(environ, "UV_SYSTEM_CERTS")) {
	case "1", "t", "true", "y", "yes", "on":
		return true
	}
	return false
}

var systemWgetrcFile = "/etc/wgetrc"

func wgetTrusts(environ []string, roots []*x509.Certificate) bool {
	var files []string
	if named := envValue(environ, "SYSTEM_WGETRC"); named != "" && !filepath.IsAbs(named) {
		return false
	} else if named != "" && exists(named) {
		files = append(files, named)
	} else if exists(systemWgetrcFile) {
		files = append(files, systemWgetrcFile)
	}
	if named := envValue(environ, "WGETRC"); named != "" {
		files = append(files, named)
	} else if user := homeWgetrc(environ); user != "" && !filepath.IsAbs(user) {
		return false
	} else if user != "" && exists(user) {
		files = append(files, user)
	}
	directory, set := "", false
	for _, file := range files {
		if !filepath.IsAbs(file) {
			return false
		}
		data, err := readRegularFile(file)
		if err != nil {
			return false
		}
		for line := range strings.Lines(string(data)) {
			name, value, found := strings.Cut(line, "=")
			if found && wgetrcCommand.Replace(strings.ToLower(strings.TrimSpace(name))) == "cadirectory" {
				directory, set = strings.TrimSpace(value), true
			}
		}
	}
	if !set {
		return true
	}
	return filepath.IsAbs(directory) && certDirTrustsEvery(directory, roots)
}

func homeWgetrc(environ []string) string {
	home := envValue(environ, "HOME")
	if !envHas(environ, "HOME") {
		if home = passwdHome(); home == "" {
			return ""
		}
	}
	return home + "/.wgetrc"
}

var wgetrcCommand = strings.NewReplacer("_", "", "-", "")

const (
	proxyCertFileMaxBytes = 1 << 20
	proxyCertDirMaxFiles  = 4096
	proxyCertDirMaxBytes  = 8 << 20
)

func certDirTrustsEvery(dir string, roots []*x509.Certificate) bool {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return false
	}
	f, err := openDirNoWait(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	entries, err := f.ReadDir(proxyCertDirMaxFiles + 1)
	if (err != nil && !errors.Is(err, io.EOF)) || len(entries) > proxyCertDirMaxFiles {
		return false
	}
	pool := x509.NewCertPool()
	total := 0
	for _, entry := range entries {
		data, err := readRegularFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		if total += len(data); total > proxyCertDirMaxBytes {
			return false
		}
		pool.AppendCertsFromPEM(data)
	}
	return poolTrustsEvery(pool, roots)
}

var (
	errNotRegular   = errors.New("not a regular file")
	errFileTooLarge = errors.New("larger than the bound")
)

func readRegularFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	if info.Size() > proxyCertFileMaxBytes {
		return nil, errFileTooLarge
	}
	f, regular, size, err := openNoWait(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if !regular {
		return nil, errNotRegular
	}
	if size > proxyCertFileMaxBytes {
		return nil, errFileTooLarge
	}
	var data bytes.Buffer
	data.Grow(int(size) + bytes.MinRead)
	if _, err := data.ReadFrom(io.LimitReader(f, proxyCertFileMaxBytes+1)); err != nil {
		return nil, err
	}
	if data.Len() > proxyCertFileMaxBytes {
		return nil, errFileTooLarge
	}
	return data.Bytes(), nil
}

func proxyRoots(caPEM string) []*x509.Certificate {
	var roots []*x509.Certificate
	rest := []byte(caPEM)
	for {
		block, next := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = next
		if block.Type != "CERTIFICATE" {
			return nil
		}
		root, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil
		}
		roots = append(roots, root)
	}
	if strings.Count(caPEM, "-----BEGIN ") != len(roots) {
		return nil
	}
	return roots
}

func poolTrustsEvery(pool *x509.CertPool, roots []*x509.Certificate) bool {
	if pool == nil {
		return false
	}
	for _, root := range roots {
		if _, err := root.Verify(x509.VerifyOptions{Roots: pool}); err != nil {
			return false
		}
	}
	return true
}
