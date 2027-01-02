package workkit

type ClosedIssueFields uint8

const (
	ClosedStatus ClosedIssueFields = 1 << iota
	ClosedSidecar
	ClosedLabelRemoval
	ClosedOther
)

func (fields ClosedIssueFields) Permits(reopening bool) bool {
	if fields&ClosedLabelRemoval != 0 {
		return fields == ClosedLabelRemoval
	}
	return fields != 0 && fields&ClosedOther == 0 && (fields&ClosedStatus == 0 || reopening)
}

type PatchReopenDecision uint8

const (
	ReopenNoCheck PatchReopenDecision = iota
	ReopenAsController
	ReopenUndoKept
)

func RequireChildReopenController(matches bool, err error) error {
	if err != nil {
		return err
	}
	if !matches {
		return StatusWriteRefusal("The child stays done: only a person or the project's controller can reopen a closed child.")
	}
	return nil
}
