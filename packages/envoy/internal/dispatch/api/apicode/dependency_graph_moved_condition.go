package apicode

// DependencyGraphMoved is a write of the links between issues that lost to another write: each of its
// rounds of locks found the issues it reads moved, or it found an issue created after it took its locks.
// It applied nothing (WriteConflict).
var DependencyGraphMoved = Condition{"dependency graph moved"}

// DependencyGraphMovedText says how a write of parents or dependencies ends that other writes keep
// overtaking.
const DependencyGraphMovedText = "A write that meets other writes of the same parents or dependencies at each of its attempts " +
	"is 503 WRITE_CONFLICT with Retry-After: it changed nothing, so send the same request again. "
