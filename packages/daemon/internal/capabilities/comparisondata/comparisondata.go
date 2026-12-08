// Package comparisondata holds the data that the R44 comparison tests of
// internal/capabilities/sameoutput read and write: the inputs and answers of row 10a, which the
// TypeScript comparison writes, and the jobs of row 10d, which its test hands a copy of its test
// binary. The sameoutput directory holds the old copies and the tests that compare them.
package comparisondata

// CleanerInput is one input of clean-detail-inputs.json: a text, or a unit repeated until the text
// holds MinimumBytes UTF-8 bytes, as the TypeScript test builds it.
type CleanerInput struct {
	Name         string  `json:"name"`
	Text         *string `json:"text"`
	Unit         string  `json:"unit"`
	MinimumBytes int     `json:"minimum_bytes"`
}

// CleanerAnswer is one answer of clean-detail-answers.json: the name of an input and what the
// plugin's old cleaner answered for it.
type CleanerAnswer struct {
	Name   string `json:"name"`
	Answer string `json:"answer"`
}

// ReadersJob is one table both readers read: the old layout at contracts/fixtures/
// capability-redaction.json three directories above Old, which the old reader runs from, and the
// harness layout at Path under Root, which Cases runs from ("" for the comparison test's own
// directory, in the repository).
type ReadersJob struct {
	Name      string `json:"name"`
	Generated bool   `json:"generated"`
	Branches  bool   `json:"branches"`
	Old       string `json:"old"`
	Root      string `json:"root"`
	Path      string `json:"path"`
}
