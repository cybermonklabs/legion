package going

// SetAskAgain sets the most times a run of a asks the model again for a reply its check refused,
// which is answerAskAgain in every build but a test's: a test's control sets 2, to show what a
// second ask would do.
func (a *Answerer) SetAskAgain(times int) { a.askAgain = times }
