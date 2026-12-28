//go:build !linux

package eventstoretest

import "os/exec"

// dieWithParent leaves cmd as it is: only Linux kills a child when its parent ends.
func dieWithParent(cmd *exec.Cmd) *exec.Cmd { return cmd }
