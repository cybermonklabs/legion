package apicode

// InvalidFrame is a frame the live socket cannot read: no JSON object with a string type and sub
// in a text message, a type other than subscribe or unsubscribe, a subscribe or unsubscribe frame
// that names no sub, a view of no known shape, or a resume position of no known form.
var InvalidFrame = frame("INVALID_FRAME")
