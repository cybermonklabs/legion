package api

// 20261220050634 held-root-close: a root architect closes a root held before any of its work ran
// (dispatch://INFRA-3570): a root held from implementing for a task its owner stopped before its
// implementer's first turn, whose person decided to end it, had no agent route to done.
// `POST /legion/v1/roots/close` takes a root in `held` where no claim of the root in any role but
// the architect's ever began a turn, the record holds no open pull request of it, and GitHub shows
// no branch its plan names holding a commit the root's default branch lacks and no open pull
// request on one; the close posts "Closed by its architect before its work ran: <reason>", writes
// `done` and lingers the tree as the close of an admitted root does. Before, it refused every held
// root `409 CLOSE_AFTER_PHASE_STARTED`; every other held root is still refused so, with words that
// name the worker that began a turn, the commits, or the open pull request, and so is a held root
// with a branch GitHub holds but cannot compare with the default branch (a missing base, or no
// common ancestor), which may hold work. For a held root the route reads GitHub before it writes
// anything, and adds two answers: `502 CLOSE_BRANCHES_UNREAD` where GitHub does not answer the
// compare of a branch, the read of its ref or the list of its open pull requests, and
// `409 CLOSE_BRANCHES_UNREAD` where the root came to be held, or its plan gained a branch, after
// that read; each changes nothing, and the architect closes again. A server with no GitHub token
// source answers a held root's close `500 GITHUB_TOKEN_SOURCE_UNAVAILABLE`. Each refusal's shape
// is the one every refusal has, so a caller below this entry is answered each code as any other
// refusal code, which no plugin enumerates. No request or answer shape changes, and no value table
// widens.
const heldRootCloseContract = 20261220050634

func init() {
	registerEntry(contractEntry{id: heldRootCloseContract, slug: "held-root-close"})
}
