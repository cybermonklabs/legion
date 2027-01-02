//go:build !linux

package toolwrap

import (
	"context"
	"errors"
	"os"
	"syscall"
)

var errNoNamespace = errors.New("tool process namespaces require Linux")

func NamespaceAttrs() *syscall.SysProcAttr             { return nil }
func PrepareNamespace() error                          { return errNoNamespace }
func ProbeNamespaceTool(string) error                  { return errNoNamespace }
func CheckNamespace(context.Context, string) error     { return errNoNamespace }
func (w *wrapped) superviseNamespace(<-chan os.Signal) {}
func SignalKnown(int, uint64, syscall.Signal) error    { return errNoNamespace }

func RunHelper(args []string) (int, bool) {
	return 125, len(args) > 0 && (args[0] == ModeHelper || args[0] == ModeHelperSupervisor || args[0] == ModeHelperNamespace)
}
