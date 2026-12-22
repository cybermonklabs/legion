package testwait

import "reflect"

// packagePrefix begins the name of each function of this package, its closures and the instances
// of its generic functions among them.
var packagePrefix = reflect.TypeFor[standInDeadline]().PkgPath() + "."
