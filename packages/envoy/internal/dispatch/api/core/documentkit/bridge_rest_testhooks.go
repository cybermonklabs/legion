//go:build testhooks

package documentkit

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CommitUnknownErrorErrForTest(v *CommitUnknownError) error { return v.Err }

type CommitUnknownErrorForTest = CommitUnknownError

const NoRequirementsGapForTest = NoRequirementsGap

const ProjectDocumentReferencesSQLForTest = projectDocumentReferencesSQL

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
