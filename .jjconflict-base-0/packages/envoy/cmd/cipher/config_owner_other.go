//go:build !unix

package main

import "os"

var fileOwner = func(os.FileInfo) (int, bool) { return 0, false }
