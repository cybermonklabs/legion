package dispatchsettings

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const (
	settingsFileShown   = "~/.config/agent-secrets/config"
	renewTestSecondVar  = "AGENT_SECRETS_RENEW_TEST_SECOND"
	settingsMaxLineSize = 64 * 1024
)

var settingsFileKeys = []string{
	"AGENT_SECRETS_URL",
	"AGENT_SECRETS_SIGNIN_ISSUER",
	"AGENT_SECRETS_SIGNIN_CLIENT_ID",
	"AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE",
	"AGENT_SECRETS_MACHINE_IDENTITY",
	"AGENT_SECRETS_MACHINE_TOKEN_FILE",
	"AGENT_SECRETS_MACHINE_AUDIENCE",
	"AGENT_SECRETS_POOL_AUDIENCE",
	"AGENT_SECRETS_POOL_ACCOUNT",
}

func settingsFilePath(env Env) string {
	home := env.get("HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "agent-secrets", "config")
}

func settingsFileKind(info fs.FileInfo) string {
	mode := info.Mode()
	switch {
	case mode.IsDir():
		return "a directory"
	case mode&fs.ModeNamedPipe != 0:
		return "a named pipe"
	case mode&fs.ModeSocket != 0:
		return "a socket"
	case mode&fs.ModeCharDevice != 0:
		return "a character device"
	case mode&fs.ModeDevice != 0:
		return "a device"
	}
	return "not a plain file"
}

func readSettingsFile(env Env) (map[string]string, error) {
	path := settingsFilePath(env)
	if path == "" {
		return map[string]string{}, nil
	}
	refuse := func(message string) error {
		return &settingError{message: strings.ReplaceAll(message, path, settingsFileShown), name: "SettingsFileError"}
	}
	named, err := os.Stat(path)
	if err != nil {
		if code := readErrorCode(err); code != "ENOENT" {
			return nil, refuse("read the settings file " + path + ": " + code)
		}
		return map[string]string{}, nil
	}
	if !named.Mode().IsRegular() {
		return nil, refuse("the settings file " + path + " is not a regular file (" + settingsFileKind(named) + "); nothing was read from it")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, refuse("read the settings file " + path + ": " + readErrorCode(err))
	}
	data, err := readOwnSettings(file, path, named, refuse)
	_ = file.Close()
	if err != nil {
		return nil, err
	}
	settings := map[string]string{}
	var lines [][]byte
	for start := 0; start < len(data); {
		end := bytes.IndexByte(data[start:], '\n')
		if end < 0 {
			lines = append(lines, data[start:])
			break
		}
		lines = append(lines, data[start:start+end])
		start += end + 1
	}
	for index, raw := range lines {
		n := strconv.Itoa(index + 1)
		if len(raw)+1 > settingsMaxLineSize {
			return nil, refuse("read the settings file " + path + ": bufio.Scanner: token too long")
		}
		line := strings.TrimSpace(strings.TrimSuffix(decodeUTF8(raw), "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			return nil, refuse(path + " line " + n + " is not KEY=value")
		}
		key = strings.TrimSpace(key)
		if key == renewTestSecondVar {
			return nil, refuse(path + " line " + n + " sets " + renewTestSecondVar + ", which is for tests alone and never allowed in the settings file; remove it")
		}
		if !slices.Contains(settingsFileKeys, key) {
			return nil, refuse(path + " line " + n + " sets a key this file does not take (not printed); it takes " + strings.Join(settingsFileKeys, ", "))
		}
		settings[key] = strings.TrimSpace(value)
	}
	return settings, nil
}

func readOwnSettings(file *os.File, path string, named fs.FileInfo, refuse func(string) error) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, refuse("read the settings file " + path + ": " + readErrorCode(err))
	}
	opened, _ := info.Sys().(*syscall.Stat_t)
	seen, _ := named.Sys().(*syscall.Stat_t)
	if opened == nil || seen == nil || opened.Dev != seen.Dev || opened.Ino != seen.Ino || !info.Mode().IsRegular() {
		return nil, refuse("the settings file " + path + " changed while it was opened; nothing was read from it")
	}
	if uid := os.Getuid(); uid >= 0 && int(opened.Uid) != uid && opened.Uid != 0 {
		return nil, refuse("the settings file " + path + " is owned by uid " + strconv.FormatUint(uint64(opened.Uid), 10) + ", not by this user (uid " + strconv.Itoa(uid) + "), and it names the broker this machine proves its identity to; nothing in it was read: make it yours, or remove it")
	}
	if mode := opened.Mode & 0o777; mode&0o022 != 0 {
		return nil, refuse("the settings file " + path + " can be written by its group or by others (mode " + leftPad(strconv.FormatUint(uint64(mode), 8), 4) + "), and it names the broker this machine proves its identity to; nothing in it was read: run chmod go-w " + path)
	}
	data, err := io.ReadAll(file)
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) {
			return nil, refuse("read the settings file " + path + ": " + readErrorCode(errno))
		}
		return nil, refuse("read the settings file " + path + ": an error")
	}
	return data, nil
}

func leftPad(text string, width int) string {
	for len(text) < width {
		text = "0" + text
	}
	return text
}
