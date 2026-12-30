package specgraph

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

var ErrSelector = errors.New("specgraph: selector is not <import path> <TopLevelTestName> for runner go or <model id> <property> for runner models")

var topLevelTestName = regexp.MustCompile(`^Test(?:[A-Z0-9_][A-Za-z0-9_]*)?$`)

func ParseSelector(selector string) (importPath, name string, err error) {
	path, test, ok := strings.Cut(selector, " ")
	if !ok || !importPathForm(path) || !topLevelTestName.MatchString(test) {
		return "", "", fmt.Errorf("%w: %q", ErrSelector, Cut(selector))
	}
	return path, test, nil
}

const ModelsPackagePrefix = "models:"

func MatchTests(t Test, ran []TestOutcome) ([]TestOutcome, error) {
	var path, name string
	var err error
	switch t.Runner {
	case "go":
		path, name, err = ParseSelector(t.Selector)
	case "models":
		path, name, err = ParseModelSelector(t.Selector)
		path = ModelsPackagePrefix + path
	default:
		return nil, runnerSelectorError(t.Runner)
	}
	if err != nil {
		return nil, err
	}
	var matched []TestOutcome
	for _, o := range ran {
		if o.Package == path && o.Test == name {
			matched = append(matched, o)
		}
	}
	return matched, nil
}

func runnerSelectorError(runner string) error {
	return fmt.Errorf("%w: runner %q", ErrSelector, Cut(runner))
}

func importPathForm(path string) bool {
	if path == "" || strings.ContainsFunc(path, unicode.IsSpace) {
		return false
	}
	for _, element := range strings.Split(path, "/") {
		if element == "" || element == "." || element == ".." {
			return false
		}
	}
	return !strings.HasPrefix(path, ".")
}
