package apicode

// DependencyGraphMoved is a write of the links between issues whose attempts each found the issues it
// reads moved by another write. It applied nothing (WriteConflict).
var DependencyGraphMoved = Condition{"dependency graph moved"}
