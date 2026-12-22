package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// TaskBranch names an unassigned task's branch when no task holds the issue's branch.
func TaskBranch(issue, id string) string {
	return TaskBranchInPlan(issue, id, false)
}

// TaskBranchInPlan names an unassigned task's branch without taking an incumbent's bare ref.
func TaskBranchInPlan(issue, id string, bareTaken bool) string {
	if id == DefaultTask && !bareTaken {
		return claim.IssueBranch(issue)
	}
	return claim.TaskBranch(issue, TaskSlug(id))
}

// hashedPrefix and hashedBytes make a slug of a hash (TaskSlug): `t-`, then the first hashedBytes
// bytes of the SHA-256 of the id, written as 2 × hashedBytes lower-case hexadecimal characters.
const (
	hashedPrefix = "t-"
	hashedBytes  = 6
)

// TaskSlug is the name a task's id gives its branch and its directory (claim.TaskBranch): the id
// itself when it has a slug's shape (claim.IsTaskSlug) and not the shape of a hash's slug
// (hashShaped), else `t-` and the first 12 lower-case hexadecimal characters of the SHA-256 of the
// id. A block id can be a UUID, and FromBlocks holds an id to no grammar, so an id with a capital
// letter, a slash, two dots or more than 40 characters would make no valid branch or no stable
// directory; its hash makes both. An id of a hash's shape is hashed as well: else the id that is
// the hash of another id of the plan would take that id's slug, and the two tasks one branch and
// one working copy. So no id kept whole is any id's hash, and two ids give one slug only by a
// collision of the hash.
func TaskSlug(id string) string {
	if claim.IsTaskSlug(id) && !hashShaped(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return hashedPrefix + hex.EncodeToString(sum[:hashedBytes])
}

// hashShaped reports whether slug has the shape of a slug TaskSlug makes from a hash: `t-` and
// 12 lower-case hexadecimal characters.
func hashShaped(slug string) bool {
	digits, ok := strings.CutPrefix(slug, hashedPrefix)
	return ok && len(digits) == 2*hashedBytes && strings.Trim(digits, "0123456789abcdef") == ""
}
