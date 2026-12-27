package runtime

// CompactInstructions is what Legion asks every agent program to keep in a compaction's summary. The daemon sends it
// with the compaction where the program takes a text there, and the launch configures it where the program does not.
const CompactInstructions = "Write the summary as text. " +
	"Keep what the rest of this task needs: the task itself, the decisions you made, the files you changed, " +
	"the commands you ran and what they answered, and what is still open. " +
	"Keep every issue key, file path, branch name, commit id and pull request number you still need. " +
	"Drop the full text of a file you read and the full output of a command that passed."
