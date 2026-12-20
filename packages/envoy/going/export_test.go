package going

// SetAskAgain sets the most times a run of a asks the model again for a reply its check refused,
// which is answerAskAgain in every build but a test's: a test's control sets 2, to show what a
// second ask would do.
func (a *Answerer) SetAskAgain(times int) { a.askAgain = times }

// The sentences the check asks the model again with, and the server's own answer in place of a
// reply its rules refuse, so a test builds the sentence it wants as the program does and reads no
// copy of the words.
const (
	NoLinkRead          = noLinkRead
	NoAnswerBesideItems = noAnswerBesideItems
	NoneWithoutRead     = noneWithoutRead
	CountsWithoutRead   = countsWithoutRead
	ChartWithoutRead    = chartWithoutRead
	UncheckedAnswer     = uncheckedAnswer
	// BlockNoneGuide is what the structured call is told of its block field, so a test holds the
	// call carries it and reads no copy of the words.
	BlockNoneGuide = blockNoneGuide
)

// AnswerRules is the run's system message, so a test holds that a call sends it and reads none of
// its words.
var AnswerRules = answerRules
