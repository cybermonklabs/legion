package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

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
	return hashedSlug(id)
}

// hashedSlug is the slug of id's hash (TaskSlug): `t-` and the first 12 lower-case hexadecimal
// characters of the SHA-256 of the id.
func hashedSlug(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hashedPrefix + hex.EncodeToString(sum[:hashedBytes])
}

// maxAgentName is the longest name of an agent, in bytes: the bound of the agent grammar, which
// claim.AgentToken holds a name to.
const maxAgentName = 32

// subOwnerPrefix begins the name of each sub-owner's agent (SubOwnerAgent): the claim role of a
// sub-owner and a dash. IsSubOwnerAgent tells such a name by it.
const subOwnerPrefix = string(claim.RoleSubOwner) + "-"

// SubOwnerAgent is the name of the agent of task's sub-owner, the last part of its claim token
// (claim.AgentToken), whose claim's role is claim.RoleSubOwner: subOwnerPrefix and the task's slug
// (TaskSlug) where that is at most maxAgentName bytes, a slug of at most 22, else subOwnerPrefix
// and the slug of the id's hash (hashedSlug), 24 bytes. It is the one statement of the name, so the
// sub-owner of one task has one claim token for every version and generation of its issue, and
// the name is derived from the id, never stored. Two ids give one name only by a collision of the
// hash, which no slug kept whole can take, since TaskSlug hashes an id of the hash's shape; so
// Validate refuses two tasks with a sub-owner whose agents take one name.
func SubOwnerAgent(task string) claim.Agent {
	if name := subOwnerPrefix + TaskSlug(task); len(name) <= maxAgentName {
		return claim.Agent(name)
	}
	return claim.Agent(subOwnerPrefix + hashedSlug(task))
}

// IsSubOwnerAgent reports whether agent is the agent of a task's sub-owner (SubOwnerAgent): a name
// that starts with subOwnerPrefix. A step's agent is named for its role, the role's own name or a
// numbered one (record.NameAgents, claim.RoleAgentName), and the configuration refuses a role of
// the deployment named `sub-owner` or starting with subOwnerPrefix, so no step's agent is so named.
// The record's test of a claim (record.SubOwnerOf) asks it.
func IsSubOwnerAgent(agent claim.Agent) bool {
	return strings.HasPrefix(string(agent), subOwnerPrefix)
}

// hashShaped reports whether slug has the shape of a slug TaskSlug makes from a hash: `t-` and
// 12 lower-case hexadecimal characters.
func hashShaped(slug string) bool {
	digits, ok := strings.CutPrefix(slug, hashedPrefix)
	return ok && len(digits) == 2*hashedBytes && strings.Trim(digits, "0123456789abcdef") == ""
}
