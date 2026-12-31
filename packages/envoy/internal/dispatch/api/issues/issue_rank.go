package issues

const issueRankText = "rank is {before, after}: the issues this one lands directly before and after in the one board " +
	"order across every project (rank in byte order, then creation time, then key), each an issue of any project the " +
	"caller may see; a move naming one lands directly next to it. A neighbour no issue holds, and one of another project " +
	"the caller may not see, are 400 RANK_INPUT 'rank neighbor does not exist'; the issue itself is 'rank neighbor must " +
	"name another issue'; and an after that does not come before before is 'rank neighbors are not ordered'. A move " +
	"between two neighbours of one rank gives each issue of that rank from before on a new rank that keeps every issue's " +
	"place, each with an issue.updated naming the moved issue as its cause; while a process of an earlier release still " +
	"serves, that move is 409 RANK_CONTENDED, and so is any move whose place changed three times under it; neither " +
	"changes anything."
