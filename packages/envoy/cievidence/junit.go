package cievidence

import "github.com/sjawhar/envoy/internal/junit"

// BuildTestCase is a test case as identified in a Bazel target report.
type BuildTestCase struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// AppendJUnitCases keeps Bazel's qualified test names and appends nothing for an unreadable report.
func AppendJUnitCases(dst []BuildTestCase, body []byte) ([]BuildTestCase, error) {
	read, err := junit.Parse(body)
	if err != nil {
		return dst, err
	}
	for _, c := range read {
		name := c.Name
		if c.Class != "" {
			name = c.Class + "." + name
		}
		dst = append(dst, BuildTestCase{Name: name, Status: c.Status})
	}
	return dst, nil
}
