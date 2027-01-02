//go:build !linux

package toolwrap

import (
	"context"
	"errors"
	"os"
	"syscall"
)

var errNoNamespace = errors.New("tool process namespaces require Linux")

func NamespaceAttrs() *syscall.SysProcAttr                       { return nil }
func NamespaceAttrsFor(*Identity) (*syscall.SysProcAttr, error)  { return nil, errNoNamespace }
func PrepareNamespace() error                                    { return errNoNamespace }
func ProbeNamespaceTool(string, *Identity) error                 { return errNoNamespace }
func CheckNamespace(context.Context, string) error               { return errNoNamespace }
func CheckNamespaceFor(context.Context, string, *Identity) error { return errNoNamespace }
func (w *wrapped) superviseNamespace(<-chan os.Signal)           {}
func SignalKnown(int, uint64, syscall.Signal) error              { return errNoNamespace }
