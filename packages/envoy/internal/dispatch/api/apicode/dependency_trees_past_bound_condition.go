package apicode

// DependencyTreesPastBound is a dependency or parent whose check would read more issue trees than one
// write may lock.
var DependencyTreesPastBound = Condition{"dependency trees past bound"}
