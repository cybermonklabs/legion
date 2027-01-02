package dispatchsettings

import "errors"

func readSecretFile(name, path string) (string, error) {
	return "", errors.New(name + " names a file that could not be read (ENOENT)")
}
