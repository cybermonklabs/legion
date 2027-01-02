package apicode

// DependencyGraphMoved is a write of the links between issues that lost to another write: each of its
// rounds of locks found the issues it reads moved, or it found an issue created after it took its locks.
// It applied nothing (WriteConflict).
var DependencyGraphMoved = Condition{"dependency graph moved"}
