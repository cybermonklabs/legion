package entitlement

// Stopped closes once everything Start runs has returned after its context ended, the channels'
// stops included, so a test closes its stand-in only after the view's last call.
func Stopped(v *View) <-chan struct{} { return v.stopped }
