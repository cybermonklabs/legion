package waysback

// Keeping says what a migration that carries no way back leaves when a rollback goes past it.
type Keeping int

const (
	// Kept: the migration stays recorded, and the release before reads the store it leaves.
	Kept Keeping = iota + 1
	// Restore: the release before cannot read the store it leaves, so a rollback past it restores
	// the database from a backup taken before it applied.
	Restore
)

// NoWayBack classifies each migration of this release that carries no way back.
var NoWayBack = map[int]Keeping{}
