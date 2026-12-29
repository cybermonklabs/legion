package docs

// A test writes a revision directly on purpose, to build the race the fence decides.
var testRevision = `update document_block_versions set version = 9 where artifact_id = $1` // allowed: a test file
