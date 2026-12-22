package going

// SetAskAgain sets the most times a run of a asks the model again for a reply its check refused,
// which is answerAskAgain in every build but a test's: a test's control sets 2, to show what a
// second ask would do.
func (a *Answerer) SetAskAgain(times int) { a.askAgain = times }

// The sentences the check asks the model again with, and the server's own answer in place of a
// reply its rules refuse, so a test builds the sentence it wants as the program does, from the
// format and the read, the tool or the issue it names, and reads no copy of the words.
const (
	NoAnswerBesideRead      = noAnswerBesideRead
	NoCountBesideRead       = noCountBesideRead
	NoAnswerBesideUnfilled  = noAnswerBesideUnfilled
	NoAnswerBesideUnread    = noAnswerBesideUnread
	NoCountBesideUnread     = noCountBesideUnread
	NoAnswerBeforeRead      = noAnswerBeforeRead
	NoAnswerBeforeAnyRead   = noAnswerBeforeAnyRead
	NoAnswerBesideNamedRows = noAnswerBesideNamedRows
	NoAnswerBesideKindRows  = noAnswerBesideKindRows
	NoTextBeforeSearch      = noTextBeforeSearch
	NoSessionBeforeRead     = noSessionBeforeRead
	NoIssueBeforeRead       = noIssueBeforeRead
	NoLinkRead              = noLinkRead
	NoneWithoutRead         = noneWithoutRead
	CountsBeforeRead        = countsBeforeRead
	CountsWithoutRead       = countsWithoutRead
	ChartBeforeRead         = chartBeforeRead
	ChartWithoutRead        = chartWithoutRead
	BlockNumber             = blockNumber
	UncheckedAnswer         = uncheckedAnswer
)

// The parts of a run's system message (answerRun.systemMessage), so a test holds how a message is
// composed of them and reads none of their words.
const ReadRules = readRules

var (
	AnswerRules = answerRules
	RosterRule  = rosterRule
)
