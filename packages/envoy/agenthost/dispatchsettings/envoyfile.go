package dispatchsettings

import (
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type dispatchSection struct {
	Enabled   *bool
	ServerURL *string
	Token     *string
}

type checkoutConfig struct {
	Path     string
	Invalid  bool
	Error    string
	Dispatch dispatchSection
}

type envoyConfig struct {
	Path     string
	Failed   bool
	Error    string
	Dispatch dispatchSection
	Checkout *checkoutConfig
	Missing  *Missing
	Warnings []string
}

type parsedKind int

const (
	fileAbsent parsedKind = iota
	fileInvalid
	fileValid
)

type parsedFile struct {
	kind     parsedKind
	link     *string
	reason   string
	dispatch dispatchSection
}

func danglingLink(filePath string) *string {
	info, err := os.Lstat(hookkit.WellFormed(filePath))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	target, err := os.Readlink(hookkit.WellFormed(filePath))
	if err != nil {
		return nil
	}
	return &target
}

func parseEnvoyFile(filePath string, checkout bool) parsedFile {
	text, err := readFileText(filePath)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") || hookkit.HasErrnoCode(err, "ENOTDIR") {
			absent := parsedFile{kind: fileAbsent}
			if !checkout {
				absent.link = danglingLink(filePath)
			}
			return absent
		}
		return parsedFile{kind: fileInvalid, reason: filePath + ": could not be read (" + hookkit.MessageFor(err) + ")"}
	}
	var value any
	valid := jsonValid(text)
	if valid {
		value, err = decodeJSONValue(text)
	}
	if !valid || err != nil {
		reason := filePath + ": invalid JSON"
		if position, found := jsonErrorPosition(hookkit.UTF16(text)); found {
			reason += " at " + position
		}
		return parsedFile{kind: fileInvalid, reason: reason}
	}
	if object, ok := value.(hookkit.Object); ok {
		if _, has := object.Get("natsUrls"); has {
			if checkout {
				return parsedFile{kind: fileInvalid, reason: filePath + ": the top-level natsUrls is not read, and a checkout's envoy.json holds only a dispatch section"}
			}
			return parsedFile{kind: fileInvalid, reason: filePath + ": the top-level natsUrls is not read; move it to envoy.natsUrls"}
		}
	}
	if issue := fileSchemaIssue(value, checkout); issue != nil {
		return parsedFile{kind: fileInvalid, reason: describeSchemaIssue(filePath, issue)}
	}
	return parsedFile{kind: fileValid, dispatch: dispatchSectionOf(value)}
}

func moveNotice(oldFile, newFile, move string) string {
	oldDevice, oldKnown := statDevice(filepath.Dir(oldFile))
	ancestor := filepath.Dir(newFile)
	newDevice, newKnown := statDevice(ancestor)
	for !newKnown && filepath.Dir(ancestor) != ancestor {
		ancestor = filepath.Dir(ancestor)
		newDevice, newKnown = statDevice(ancestor)
	}
	if oldKnown && newKnown && oldDevice != newDevice {
		return oldFile + " is not read, and is on another filesystem than " + newFile + " (a mount): create " + newFile + ", and move " + oldFile + " on the machine that owns it"
	}
	return oldFile + " is not read: " + move
}

func oldUserFileNotice(filePath string, env Env) (string, bool) {
	home := homeDirectory(env)
	old := filepath.Join(home, ".config", "opencode", "envoy.json")
	if !exists(old) {
		return "", false
	}
	selected := resolvePath(filePath)
	userFile := resolvePath(home, ".config", "legion", "envoy.json")
	if selected == userFile {
		return moveNotice(old, userFile, "mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/"), true
	}
	for _, harness := range []string{"omp", "claude"} {
		directory, set := namedDirectory(harness, env)
		if set && filepath.IsAbs(directory) && selected == resolvePath(directory, "envoy.json") {
			return old + " is not read for this profile; copy or link it to " + filePath + ", or write that file", true
		}
	}
	configHome, set := env.nonEmpty("XDG_CONFIG_HOME")
	if neutral, err := neutralConfig(env); set && filepath.IsAbs(configHome) && err == nil && selected == resolvePath(neutral) {
		return old + " is not read under XDG_CONFIG_HOME=" + configHome, true
	}
	return "", false
}

func readEnvoyConfig(filePath string, env Env, cwd string) envoyConfig {
	resolvedChosen := resolvePath(filePath)
	checkoutPath := resolvePath(cwd, ".envoy", "envoy.json")
	oldCheckout := resolvePath(cwd, ".opencode", "envoy.json")
	chosen := parseEnvoyFile(filePath, false)
	checkoutFile := parsedFile{kind: fileAbsent}
	if checkoutPath != resolvedChosen {
		checkoutFile = parseEnvoyFile(checkoutPath, true)
	}
	oldCheckoutThere := oldCheckout != resolvedChosen && exists(oldCheckout)
	if chosen.kind == fileInvalid {
		return envoyConfig{Path: filePath, Failed: true, Error: chosen.reason}
	}
	config := envoyConfig{Path: filePath, Dispatch: chosen.dispatch, Warnings: []string{}}
	switch checkoutFile.kind {
	case fileInvalid:
		config.Checkout = &checkoutConfig{Path: checkoutPath, Invalid: true, Error: checkoutFile.reason}
	case fileValid:
		config.Checkout = &checkoutConfig{Path: checkoutPath, Dispatch: checkoutFile.dispatch}
	}
	checkoutMissing := checkoutFile.kind == fileAbsent || (checkoutFile.kind == fileInvalid && !exists(checkoutPath))
	if checkoutPath == resolvedChosen {
		checkoutMissing = chosen.kind == fileAbsent
	}
	if oldCheckout != resolvedChosen && checkoutMissing && oldCheckoutThere {
		move := "mkdir -p " + shellQuote(filepath.Dir(checkoutPath)) + " && mv " + shellQuote(oldCheckout) + " " + shellQuote(checkoutPath)
		config.Warnings = []string{moveNotice(oldCheckout, checkoutPath, move)}
	}
	if chosen.kind == fileAbsent {
		config.Missing = &Missing{Link: chosen.link}
		if notice, found := oldUserFileNotice(filePath, env); found {
			config.Missing.OldUserFileNotice = &notice
		}
	}
	return config
}
