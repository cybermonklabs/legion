//go:build natslive

package aws_test

import (
	"errors"
	"strings"
)

const archiveWarning = "Archives that need user objects retained in the restore target lose schema-migration compatibility support, even when the restore command accepts them."

func archiveWarningMissing(output string) error {
	if !strings.Contains(output, archiveWarning) {
		return errors.New("rendered command output lacks the archive warning")
	}
	return nil
}
