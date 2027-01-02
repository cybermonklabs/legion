package apicode

var (
	DocumentMissingRefusal     = Refusal{Condition: DocumentMissing, Code: ArtifactNotFound}
	DocumentDeletedRefusal     = Refusal{Condition: DocumentDeleted, Code: ArtifactDeleted}
	ArtifactNotDocumentRefusal = Refusal{Condition: ArtifactNotDocument, Code: NotDocument}
	SpecFormBrokenRefusal      = Refusal{Condition: SpecFormBroken, Code: SpecForm}
)

var (
	DocumentServiceDownRefusal   = Refusal{Condition: DocumentServiceDown, Code: DocServiceUnavailable}
	documentUnloadableRefusal    = Refusal{Condition: DocumentHistoryUnloadable, Code: DocumentUnloadable}
	DocumentNewerContentRefusal  = Refusal{Condition: DocumentNewerContent, Code: DocNewerContent}
	DocumentPointerBrokenRefusal = Refusal{Condition: DocumentPointerBroken, Code: InvalidMarkdown}
	documentOutsideSchemaRefusal = Refusal{Condition: DocumentOutsideSchema, Code: DocSchema}
)

// SelectedPlanRefusals adds the refusals of a write or a read that reads the plan version its
// issue's workflow selected. That read answers for the version's text too, so a caller also adds
// StoredVersionRefusals where it renders the version's blocks, DocumentRefusals where it asks the
// document service as well, and DocumentNewerContentRefusal alone where it only admits the version.
func SelectedPlanRefusals(more ...Refusal) []Refusal {
	return append(more,
		Refusal{Condition: SelectedPlanVersionMissing, Code: NotFound},
		Refusal{Condition: SelectedPlanMalformed, Code: InvalidMarkdown},
	)
}

// StoredVersionRefusals adds the refusals of a read that renders a stored version of a document.
func StoredVersionRefusals(more ...Refusal) []Refusal {
	return append(more, DocumentNewerContentRefusal, documentOutsideSchemaRefusal, DocumentPointerBrokenRefusal)
}

// FinalDocumentRefusals is DocumentRefusals for a route that answers a block pointer that breaks a rule as any
// other text outside the schema.
func FinalDocumentRefusals(more ...Refusal) []Refusal {
	return append(more, DocumentServiceDownRefusal, documentUnloadableRefusal, DocumentNewerContentRefusal, documentOutsideSchemaRefusal)
}

func DocumentRefusals(more ...Refusal) []Refusal {
	return StoredVersionRefusals(append(more, DocumentServiceDownRefusal, documentUnloadableRefusal)...)
}
