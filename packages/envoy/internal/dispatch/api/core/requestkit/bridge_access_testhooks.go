//go:build testhooks

package requestkit

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AnswerEndedQueryForTest = answerEndedQuery

const KeyedClaimTriesForTest = KeyedClaimTries

var RegisterAuthSecondsForTest = RegisterAuthSeconds

const SightUnsetForTest = SightUnset

const StoredFilePickerUploadForTest = storedFilePickerUpload
