//go:build multiprocess

package main

import "os"

func zzNegativeControlMultiprocess() { os.Remove("/nonexistent/legion-quality-control") }
