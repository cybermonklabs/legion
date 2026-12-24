package apitest

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strconv"
)

const apiTestParallelism = 8

// Run sets the API tests' defaults and applies service lifecycles in order,
// outermost first. The caller supplies only the lifecycles its tests need.
func Run(run func() int, lifecycles ...func(func() int) int) int {
	if err := flag.Set("test.parallel", strconv.Itoa(apiTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	if err := sendDefaultLoggerToFile(); err != nil {
		fmt.Fprintf(os.Stderr, "dispatch api tests: %v\n", err)
		os.Exit(1)
	}
	for i := len(lifecycles) - 1; i >= 0; i-- {
		inner, lifecycle := run, lifecycles[i]
		run = func() int { return lifecycle(inner) }
	}
	return run()
}

func sendDefaultLoggerToFile() error {
	file, err := os.CreateTemp(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "dispatch-api-default-logger-*.log")
	if err != nil {
		return fmt.Errorf("make the default logger's file: %w", err)
	}
	log.SetOutput(file)
	fmt.Fprintf(os.Stderr, "dispatch api tests: the default logger writes to %s\n", file.Name())
	return nil
}
