package runtime

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
)

type SecretFile struct {
	Variable, Path, Value string
}

func WriteSecretFiles(stateDir string, files []SecretFile, modes paneuser.Modes) error {
	if err := modes.MakeDir(SecretsDir(stateDir), modes.Dir()); err != nil {
		return err
	}
	for _, file := range files {
		if err := modes.WriteFile(file.Path, modes.File(), file.Value); err != nil {
			return fmt.Errorf("write the %s file: %w", file.Variable, err)
		}
	}
	return nil
}

func WriteSecretFile(stateDir, name, variable, value string, modes paneuser.Modes) (string, error) {
	path := SecretFilePath(stateDir, name)
	if err := WriteSecretFiles(stateDir, []SecretFile{{Variable: variable, Path: path, Value: value}}, modes); err != nil {
		return "", err
	}
	return path, nil
}

const DispatchTokenFileName = "dispatch-token"

func WriteDispatchTokenFile(stateDir, token string, modes paneuser.Modes) (string, error) {
	return WriteSecretFile(stateDir, DispatchTokenFileName, "DISPATCH_TOKEN", token, modes)
}
