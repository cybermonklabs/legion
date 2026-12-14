package api

// 20261214173028 wait-id-without-slash: `POST /legion/v1/claims/wait-news` refuses a `waitId` that
// holds `/` with `WAIT_ID_INVALID` (400), and records nothing. A declared wait's obligation is
// named `<agent token>/<wait id>` and its wake's task `wait:<agent token>/<wait id>`; an agent token
// holds `/`, so only a wait id without one splits back into the two. `POST /legion/v1/claims/wait`
// takes no wait id: the daemon mints it, and a minted id holds no `/`, so a plugin that reports news
// of the id it was given is never refused.
const waitIdWithoutSlashContract = 20261214173028

func init() {
	registerEntry(contractEntry{id: waitIdWithoutSlashContract, slug: "wait-id-without-slash"})
}
