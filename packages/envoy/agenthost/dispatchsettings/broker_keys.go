package dispatchsettings

import (
	"os"
	"path/filepath"
)

const (
	keyDirVar    = "AGENT_SECRETS_KEY_DIR"
	roleKeyFile  = "key.pem"
	roleKeyNamed = "this role's agent-secrets key in the directory " + keyDirVar + " names"
)

func readKeyFile(dir string) (string, bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, roleKeyFile))
	if err != nil {
		code := readErrorCode(err)
		if code == "ENOENT" {
			return "", false, nil
		}
		return "", false, newSettingError("read " + roleKeyNamed + ": " + code)
	}
	return decodeUTF8(raw), true, nil
}

func readRequiredRoleKeyPEM(dir string) (string, error) {
	pem, found, err := readKeyFile(dir)
	if err != nil {
		return "", err
	}
	if !found {
		return "", newSettingError("read " + roleKeyNamed + ": ENOENT")
	}
	return pem, nil
}

func roleKey(dir string) (*dpopKey, error) {
	pem, err := readRequiredRoleKeyPEM(dir)
	if err != nil {
		return nil, err
	}
	return importDPoPKey(pem, roleKeyNamed, true)
}

func machineKey(env Env, boxKey *dpopKey) (*dpopKey, error) {
	if boxKey != nil {
		return boxKey, nil
	}
	dir := env.trimmed(keyDirVar)
	switch env.trimmed(identityVar) {
	case identityKubernetes, identityOIDC, identityPane:
		if dir != "" {
			return roleKey(dir)
		}
	}
	return newDPoPKey(), nil
}
