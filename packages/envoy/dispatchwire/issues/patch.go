package issues

// Patch is the part of a change of an issue that Legion's daemon sends, without the member actor,
// which names its writer.
type Patch struct {
	Status         *string   `json:"status,omitempty" nullable:"true" closedset:"issue_status"`
	LabelsAdd      *[]string `json:"labels_add,omitempty" nullable:"true"`
	ExpectedSeq    *int64    `json:"expected_sequence,omitempty" nullable:"true"`
	CheckAdmission bool      `json:"check_admission,omitempty"`
}
