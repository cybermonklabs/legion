//go:build !unix

package fileowner

import "os"

func Of(os.FileInfo) (uid int, ok bool) { return 0, false }
