package yamlerr

import (
	"errors"
	"regexp"

	"gopkg.in/yaml.v3"
)

var lineNumber = regexp.MustCompile(`\bline ([0-9]+)\b`)

func Reason(err error) string {
	reason := "the YAML does not parse"
	var typed *yaml.TypeError
	if errors.As(err, &typed) {
		reason = "the YAML holds a value of another kind than the file takes"
	}
	if match := lineNumber.FindStringSubmatch(err.Error()); match != nil {
		return reason + " at line " + match[1]
	}
	return reason
}
