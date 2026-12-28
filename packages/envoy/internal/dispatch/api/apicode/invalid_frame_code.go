package apicode

// InvalidFrame is a frame the live socket cannot read: a view of no known shape, or a resume seq
// that is not a decimal change position.
var InvalidFrame = frame("INVALID_FRAME")
