// Package editorengine runs the editor's own Markdown code in V8 inside Dispatch's server.
package editorengine

import "errors"

// ErrUnavailable is every answer of a build without the editor's code.
var ErrUnavailable = errors.New("this build holds no editor code: it needs cgo, Linux and the build tag editorengine")
