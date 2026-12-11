package example

/* Follow dispatch://case for details. */ // want ".+"
func Dispatch() {}

/* Follow #123 for details. */ // want ".+"
func Number() {}

/* Follow INFRA-123 for details. */ // want ".+"
func Issue() {}

// This version has #12 steps, an HTML entity &#123, and x#123 is an identifier.
func Quiet() {}

var Text = "dispatch://INFRA-123 #123 INFRA-123"
