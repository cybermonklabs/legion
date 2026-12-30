package apicode

// DependencyGraphMoved is a write of the links between issues that lost to another write: each of its
// attempts found the issues it reads moved, it found an issue created after it took its locks, or
// PostgreSQL ended it as a deadlock. It applied nothing (WriteConflict).
var DependencyGraphMoved = Condition{"dependency graph moved"}
