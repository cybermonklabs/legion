package apicode

var (
	DocumentPastSizeBoundRefusal   = Refusal{Condition: BodyTooLarge, Code: CapExceededTooLarge}
	RetiredDocumentWrittenRefusal  = Refusal{Condition: RetiredDocumentWritten, Code: DocumentRetired}
	RetiredDecisionsWrittenRefusal = Refusal{Condition: RetiredDecisionsDocumentWritten, Code: DecisionsAreNodes}
	PointerIndexOwedRefusal        = Refusal{Condition: ReferencedBlockIndexOwed, Code: BlockIndexOwed}

	markdownRefusedRefusal      = Refusal{Condition: MarkdownRefused, Code: InvalidMarkdown}
	AskBlockRefusedRefusal      = Refusal{Condition: AskBlockRefused, Code: InvalidAskBlock}
	CiCheckRuleBrokenRefusal    = Refusal{Condition: CICheckRuleBroken, Code: InvalidCICheck}
	CheckBranchesInvalidRefusal = Refusal{Condition: CheckBranchesInvalid, Code: InvalidCheckBranches}
)

func PlanDocumentWriteRefusals(more ...Refusal) []Refusal {
	return append(more,
		Refusal{Condition: PlanDocumentWriterNotHolder, Code: RunReportForbidden},
		Refusal{Condition: PlanDocumentGrantStale, Code: RunReportConflict},
		ProjectNotCoveredRefusal,
	)
}

func MarkdownWriteRefusals(more ...Refusal) []Refusal {
	return append(more, markdownRefusedRefusal, AskBlockRefusedRefusal, CiCheckRuleBrokenRefusal, CheckBranchesInvalidRefusal,
		DocumentPastSizeBoundRefusal)
}

func DocumentContentRefusals(more ...Refusal) []Refusal {
	return DocumentRefusals(append(MarkdownWriteRefusals(more...), RetiredDocumentWrittenRefusal)...)
}
