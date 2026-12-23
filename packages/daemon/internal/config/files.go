package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/fileerr"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

const DeploymentInstructionsFile = "deployment-instructions.md"

const PlanGuidanceFile = "plan-guidance.md"

func DeploymentInstructionsCopy(stateDir string) string {
	return filepath.Join(stateDir, DeploymentInstructionsFile)
}

func PlanGuidanceCopy(stateDir string) string {
	return filepath.Join(stateDir, PlanGuidanceFile)
}

const ExperimentsDir = "experiments"

const MemoryInstructionsFile = "memory-instructions.md"

func VariantInstructionsFile(stateDir, experiment string, variant Variant) string {
	if variant.MemoryBlock {
		return filepath.Join(stateDir, MemoryInstructionsFile)
	}
	return filepath.Join(stateDir, ExperimentsDir, experiment, variant.Name+".md")
}

func ReadSecretPointer(variable, file string) (string, error) {
	contents, err := os.ReadFile(file)
	if err != nil {
		return "", unreadable(variable, err)
	}
	secret := strings.TrimSpace(string(contents))
	if secret == "" {
		return "", fmt.Errorf("%s names %s, which is empty", variable, file)
	}
	return secret, nil
}

func unreadable(variable string, err error) error {
	return fmt.Errorf("%s names a file that could not be read: %w", variable, fileerr.Err(err))
}

func ReadPrivateSecretPointer(variable, file string) (string, error) {
	return readSecretFile(variable, file, func(os.FileInfo) secretMode { return ownerOnly })
}

func ReadGroupSecretPointer(variable, file string) (string, error) {
	return readSecretFile(variable, file, func(info os.FileInfo) secretMode {
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid == mountOwner && readerUID() != int(mountOwner) {
			return groupMount
		}
		return ownerOnly
	})
}

var readerUID = os.Geteuid

var mountOwner uint32 = 0

type secretMode struct {
	forbidden os.FileMode
	says, fix string
}

var (
	ownerOnly  = secretMode{0o077, "is readable by its group or others", "chmod 0600 it"}
	groupMount = secretMode{0o027, "is writable by its group or open to others", "chmod g-w,o-rwx it, or mount it with defaultMode: 0440"}
)

func readSecretFile(variable, file string, modeFor func(os.FileInfo) secretMode) (string, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", unreadable(variable, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", unreadable(variable, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s names %s, which is not a regular file", variable, file)
	}
	if m, mode := modeFor(info), info.Mode().Perm(); mode&m.forbidden != 0 {
		return "", fmt.Errorf("%s %s %s (mode %#o); %s", variable, file, m.says, mode, m.fix)
	}
	contents, err := io.ReadAll(f)
	if err != nil {
		return "", unreadable(variable, err)
	}
	token := strings.TrimSpace(string(contents))
	if token == "" {
		return "", fmt.Errorf("%s names %s, which is empty", variable, file)
	}
	return token, nil
}

func (c Config) ReadInstructions() ([]byte, error) {
	return readDeploymentInstructions(c.InstructionsPath, c.instructionsUnshaped)
}

func (c ControllerConfig) ReadInstructions() ([]byte, error) {
	return readDeploymentInstructions(c.InstructionsPath, c.instructionsUnshaped)
}

func readDeploymentInstructions(path string, unshaped bool) ([]byte, error) {
	contents, err := os.ReadFile(path)
	switch {
	case err != nil && unshaped:
		return nil, unreadable("instructions", err)
	case err != nil:
		return nil, fmt.Errorf("instructions file %s could not be read: %w", path, err)
	case strings.TrimSpace(string(contents)) != "":
		return contents, nil
	case unshaped:
		return nil, errors.New("instructions names a file that is empty")
	}
	return nil, fmt.Errorf("instructions file %s is empty", path)
}

func (c ControllerConfig) MaterializeInstructions(stateDir string) (string, error) {
	contents, err := c.ReadInstructions()
	if err != nil {
		return "", err
	}
	if err := WriteDeploymentInstructions(contents, stateDir, c.Project); err != nil {
		return "", err
	}
	return DeploymentInstructionsCopy(stateDir), nil
}

func WriteDeploymentInstructions(contents []byte, stateDir, legionID string) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return writeFailure("create state directory", stateDir, "create the state directory", err)
	}
	target := DeploymentInstructionsCopy(stateDir)
	body := fmt.Sprintf("# Deployment instructions (%s)\n\n%s", legionID, contents)
	if err := writeAtomically(target, body, paneuser.Modes{}); err != nil {
		return writeFailure("write", target, "write the deployment instructions' copy in the state directory", err)
	}
	return nil
}

func writeFailure(what, path, unshaped string, err error) error {
	if pathShape(path) {
		return fmt.Errorf("%s %s: %w", what, path, osCause(err))
	}
	return fmt.Errorf("%s: %w", unshaped, osCause(err))
}

func osCause(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return linkErr.Err
	}
	return err
}

const PlanGuidanceMaxBytes = 64 << 10

func (c Config) ReadPlanGuidance() ([]byte, error) {
	return readPlanGuidance(c.PlanGuidancePath, c.planGuidanceUnshaped)
}

func readPlanGuidance(path string, unshaped bool) ([]byte, error) {
	cannotRead := func(err error) error {
		if unshaped {
			return unreadable("plan_guidance", err)
		}
		return fmt.Errorf("plan guidance file %s could not be read: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, cannotRead(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, cannotRead(err)
	}
	if !info.Mode().IsRegular() {
		if unshaped {
			return nil, errors.New("plan_guidance names a path that is not a regular file")
		}
		return nil, fmt.Errorf("plan_guidance names %s, which is not a regular file", path)
	}
	contents, err := io.ReadAll(io.LimitReader(f, PlanGuidanceMaxBytes+1))
	if err != nil {
		return nil, cannotRead(err)
	}
	if len(contents) > PlanGuidanceMaxBytes {
		if unshaped {
			return nil, fmt.Errorf("plan_guidance names a file that holds more than %d bytes, the most an owner's prompt takes of it", PlanGuidanceMaxBytes)
		}
		return nil, fmt.Errorf("plan_guidance names %s, which holds more than %d bytes, the most an owner's prompt takes of it", path, PlanGuidanceMaxBytes)
	}
	switch {
	case strings.TrimSpace(string(contents)) != "":
		return contents, nil
	case unshaped:
		return nil, errors.New("plan_guidance names a file that is empty")
	}
	return nil, fmt.Errorf("plan guidance file %s is empty", path)
}

func WritePlanGuidance(contents []byte, stateDir, legionID string) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return writeFailure("create state directory", stateDir, "create the state directory", err)
	}
	target := PlanGuidanceCopy(stateDir)
	body := fmt.Sprintf("# Plan guidance of this deployment (%s)\n\nLegion requires none of this guidance, and refuses a plan for its own rules alone.\n\n%s", legionID, contents)
	if err := writeAtomically(target, body, paneuser.Modes{}); err != nil {
		return writeFailure("write", target, "write the plan guidance's copy in the state directory", err)
	}
	return nil
}

func ReadMemoryInstructions(instructionsPath string) ([]byte, error) {
	contents, err := os.ReadFile(instructionsPath)
	shaped := pathShape(instructionsPath)
	switch {
	case err != nil && !shaped:
		return nil, unreadable("memory instructions", err)
	case err != nil:
		return nil, fmt.Errorf("memory instructions file %s could not be read: %w", instructionsPath, err)
	case strings.TrimSpace(string(contents)) != "":
		return contents, nil
	case !shaped:
		return nil, errors.New("memory instructions names a file that is empty")
	}
	return nil, fmt.Errorf("memory instructions file %s is empty", instructionsPath)
}

const tokenNameShown = "[a name that holds a token's run]"

func variantNamed(experiment, variant string) string {
	shown := func(name string) string {
		if tokenShaped(name) {
			return tokenNameShown
		}
		return name
	}
	return "experiment " + shown(experiment) + " variant " + shown(variant)
}

func ReadVariantInstructions(experiment, variant, instructionsPath string) ([]byte, error) {
	contents, err := os.ReadFile(instructionsPath)
	of, shaped := "of "+variantNamed(experiment, variant), pathShape(instructionsPath)
	switch {
	case err != nil && !shaped:
		return nil, unreadable("instructions "+of, err)
	case err != nil:
		return nil, fmt.Errorf("instructions file %s %s could not be read: %w", instructionsPath, of, err)
	case strings.TrimSpace(string(contents)) != "":
		return contents, nil
	case !shaped:
		return nil, fmt.Errorf("instructions %s names a file that is empty", of)
	}
	return nil, fmt.Errorf("instructions file %s %s is empty", instructionsPath, of)
}

func ReadHookPrompt(index int, hook Hook) (string, error) {
	key := "hook " + hook.Name + " prompt_file"
	if !nameShape(hook.Name) {
		key = fmt.Sprintf("%s[%d].prompt_file", hooksKey, index)
	}
	words, err := readPromptFile(key, hook.PromptFile, hook.promptUnshaped, os.ReadFile)
	return string(words), err
}

func readPromptFile(key, path string, unshaped bool, read func(string) ([]byte, error)) ([]byte, error) {
	contents, err := read(path)
	switch {
	case err == errPromptNotRegular && unshaped:
		return nil, fmt.Errorf("%s names a file that could not be read: %w", key, err)
	case err != nil && unshaped:
		return nil, unreadable(key, err)
	case err != nil:
		return nil, fmt.Errorf("%s %s could not be read: %w", key, path, err)
	}
	words := bytes.TrimSpace(contents)
	switch {
	case len(words) != 0:
		return words, nil
	case unshaped:
		return nil, fmt.Errorf("%s names a file that is empty", key)
	}
	return nil, fmt.Errorf("%s %s is empty", key, path)
}

var errPromptNotRegular = errors.New("not a regular file")

func readRegularPromptFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errPromptNotRegular
	}
	return io.ReadAll(f)
}

func WriteVariantInstructions(contents []byte, stateDir, legionID, experiment string, variant Variant) error {
	target := VariantInstructionsFile(stateDir, experiment, variant)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return writeFailure("create state directory", filepath.Dir(target), "create the state directory of the instructions' copy of "+variantCopyNamed(experiment, variant), err)
	}
	header := fmt.Sprintf("# %s/%s instructions (%s)", experiment, variant.Name, legionID)
	if variant.MemoryBlock {
		header = fmt.Sprintf("# Memory instructions (%s)", legionID)
	}
	if err := writeAtomically(target, header+"\n\n"+string(contents), paneuser.Modes{}); err != nil {
		return writeFailure("write", target, "write the instructions' copy of "+variantCopyNamed(experiment, variant), err)
	}
	return nil
}

func variantCopyNamed(experiment string, variant Variant) string {
	if variant.MemoryBlock {
		return "the memory block"
	}
	if field, ok := strings.CutSuffix(variant.ConfigFilesField, ".config_files"); ok {
		return field
	}
	return variantNamed(experiment, variant.Name)
}

const rolePromptsDir = "role-prompts"

func RolePromptCopy(stateDir string, name claim.Role) string {
	return filepath.Join(stateDir, rolePromptsDir, string(name)+".md")
}

func WriteRolePrompt(words []byte, stateDir string, name claim.Role) error {
	target := RolePromptCopy(stateDir, name)
	err := os.MkdirAll(filepath.Dir(target), 0o700)
	if err == nil {
		err = writeAtomically(target, "\n"+string(words)+"\n", paneuser.Modes{})
	}
	if err != nil {
		return fmt.Errorf("write the prompt's copy of role %s: %w", name, osCause(err))
	}
	return nil
}
