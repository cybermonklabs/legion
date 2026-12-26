package testwait

import "reflect"

var packagePrefix = reflect.TypeFor[standInDeadline]().PkgPath() + "."
