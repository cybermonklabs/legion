package daemon

// rankBotIssue is one issue of the c-rank-readers-bot step (readersBot). Place is its own board
// place, lower first. Pull is its pull request's number, 0 where it has none. WaitedOnBy names the
// issue that waits on it, filed after it, whose rank it inherits.
type rankBotIssue struct {
	Name       string
	Project    string
	Level      int
	Place      int
	Pull       int
	WaitedOnBy string
}

// rankBotEdit is one numeric-level write of the step's re-check.
type rankBotEdit struct {
	Name  string
	Level int
}

// rankBotFixture is the step's data: its issues in the order the step files them, Dispatch's order
// of the issues with a pull request, which the step requires Dispatch's answer to equal, and the
// level writes, in order. The step opens the pull requests in number order, so the order in which
// they become ready is their number order.
type rankBotFixture struct {
	Filed []rankBotIssue
	Want  []string
	Edits []rankBotEdit
}

// readersBotFixture is the data that the c-rank-readers-bot step runs. Its Want is an order of its
// pull requests that no simple rule over what the merge bot can read gives.
var readersBotFixture = rankBotFixture{
	Filed: []rankBotIssue{
		{Name: "G2", Project: "A", Level: 1, Place: 20, Pull: 1},
		{Name: "E", Project: "B", Level: 2, Place: 90, Pull: 2, WaitedOnBy: "T"},
		{Name: "G3", Project: "B", Level: 2, Place: 30, Pull: 3},
		{Name: "G1", Project: "A", Level: 3, Place: 10, Pull: 4},
		{Name: "T", Project: "A", Level: 2, Place: 5},
	},
	Want:  []string{"E", "G1", "G2", "G3"},
	Edits: []rankBotEdit{{Name: "G1", Level: 1}, {Name: "G2", Level: 3}},
}

// rankBotKeyNumbers answers each issue's number in its project's keys, as Dispatch gives them when
// the step files fx.Filed in order into projects of its own: 1, 2, ... in each project. readersBot
// requires the keys Dispatch gives to be these.
func rankBotKeyNumbers(fx rankBotFixture) map[string]int {
	numbers, perProject := map[string]int{}, map[string]int{}
	for _, issue := range fx.Filed {
		perProject[issue.Project]++
		numbers[issue.Name] = perProject[issue.Project]
	}
	return numbers
}
