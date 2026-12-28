package apitest

import (
	"fmt"
	"log"
	"os"
)

// SendDefaultLoggerToFile sends the default logger's lines to a new file in dir, the directory of the
// test's outputs. On stderr such a line can land inside a line of package testing, which test2json
// then reads as another test's. A TestMain calls it before the tests run, and reads dir from the
// environment itself: package textcheck lets only test files do that.
func SendDefaultLoggerToFile(dir string) error {
	file, err := os.CreateTemp(dir, "dispatch-api-default-logger-*.log")
	if err != nil {
		return fmt.Errorf("make the default logger's file: %w", err)
	}
	log.SetOutput(file)
	fmt.Fprintf(os.Stderr, "dispatch api tests: the default logger writes to %s\n", file.Name())
	return nil
}
