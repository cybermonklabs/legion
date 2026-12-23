//go:build testhooks

package api

// readersFirstVersion is the block schema version of the build that first reads decision, reading
// and ask's shaped and creates none of them: each is read from version 12 and created from version
// 15 (pmdoc/schema/blocks.json), and this build, at a later version, creates them.
const readersFirstVersion = 12
