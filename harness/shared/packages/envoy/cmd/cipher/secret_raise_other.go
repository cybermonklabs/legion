//go:build !unix

package main

import "os"

func raiseSignal(os.Signal) bool { return false }
