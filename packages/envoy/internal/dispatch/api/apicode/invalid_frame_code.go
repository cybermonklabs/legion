package apicode

// InvalidFrame is a frame the live socket cannot read: no JSON object with a string type and sub
// in a text message, a type other than subscribe or unsubscribe, a subscribe or unsubscribe frame
// that names no sub, a view of no known shape, or a resume position of no known form.
var InvalidFrame = frame("INVALID_FRAME", "A live-socket frame cannot be read: it is no JSON object with a string type and sub in a text message, its type is neither subscribe nor unsubscribe, it names no sub, or its view or resume position is of no form the socket serves.")
