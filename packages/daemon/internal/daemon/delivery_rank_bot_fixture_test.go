package daemon

type rankBotIssue struct {
	Name       string
	Project    string
	Level      int
	Place      int
	Pull       int
	WaitedOnBy string
}

type rankBotEdit struct {
	Name  string
	Level int
}

type rankBotFixture struct {
	Filed []rankBotIssue
	Want  []string
	Edits []rankBotEdit
}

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

func rankBotKeyNumbers(fx rankBotFixture) map[string]int {
	numbers, perProject := map[string]int{}, map[string]int{}
	for _, issue := range fx.Filed {
		perProject[issue.Project]++
		numbers[issue.Name] = perProject[issue.Project]
	}
	return numbers
}
