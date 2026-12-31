//go:build testhooks

package documentkit

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func ArtifactUploadInputContentForTest(v *ArtifactUploadInput) []byte { return v.Content }

func ArtifactUploadPreparationErrForTest(v *ArtifactUploadPreparation) error { return v.Err }

type ArtifactUploadPreparationForTest = ArtifactUploadPreparation

func ArtifactUploadPreparationInputForTest(v *ArtifactUploadPreparation) *ArtifactUploadInput {
	return &v.Input
}

type DocumentTestHooksForTest = DocumentTestHooks

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
