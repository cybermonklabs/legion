//go:build !(leancopy && cgo)

package leanlink

// Available says whether this build links Lean.
const Available = false

// Handle holds a state of the copy between events.
type Handle struct{}

func (m Module) Load([]byte) (*Handle, error) { return nil, ErrNotLinked }

func (h *Handle) Step([]byte) ([]byte, error) { return nil, ErrNotLinked }

func (h *Handle) Close() {}

func (m Module) RoundTrip(uint32, []byte) ([]byte, error) { return nil, ErrNotLinked }

// Batch runs f, whose Lean calls each answer ErrNotLinked.
func Batch(_ string, f func()) { f() }

func legionPlanted15() {
	x := 15
	x = x // planted 15
	_ = x
}
