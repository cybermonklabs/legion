// Stand-in for testing/internal/testdeps, which the go command does not let a module import.
package testdeps

import (
	"errors"
	"io"
	"reflect"
	"regexp"
	"time"
)

type corpusEntry = struct {
	Parent     string
	Path       string
	Data       []byte
	Values     []any
	Generation int
	IsSeed     bool
}

var errNo = errors.New("testdeps stand-in: not supported")

type TestDeps struct{}

func (TestDeps) MatchString(pat, str string) (bool, error) { return regexp.MatchString(pat, str) }
func (TestDeps) StartCPUProfile(io.Writer) error             { return errNo }
func (TestDeps) StopCPUProfile()                             {}
func (TestDeps) WriteProfileTo(string, io.Writer, int) error { return errNo }
func (TestDeps) ModulePath() string                          { return "emu" }
func (TestDeps) ImportPath() string                          { return "emu/plant" }
func (TestDeps) StartTestLog(io.Writer)                      {}
func (TestDeps) StopTestLog() error                          { return nil }
func (TestDeps) SetPanicOnExit0(bool)                        {}
func (TestDeps) CoordinateFuzzing(time.Duration, int64, time.Duration, int64, int, []corpusEntry, []reflect.Type, string, string) error {
	return errNo
}
func (TestDeps) RunFuzzWorker(func(corpusEntry) error) error { return errNo }
func (TestDeps) ReadCorpus(string, []reflect.Type) ([]corpusEntry, error) {
	return nil, nil
}
func (TestDeps) CheckCorpus([]any, []reflect.Type) error { return nil }
func (TestDeps) ResetCoverage()                          {}
func (TestDeps) SnapshotCoverage()                       {}
func (TestDeps) InitRuntimeCoverage() (string, func(string, string) (string, error), func() float64) {
	return "", nil, nil
}
