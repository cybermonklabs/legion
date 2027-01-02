package api

// 20270101202639 rank-without-an-order: `admission.rank` of `GET /legion/v1/state`, in both views, gains
// `noOrder` (`record.AdmissionRank.NoOrder`): the code and the reason with which Dispatch says that it can
// read no order of the project. It stands beside an accepted decision alone, which then comes from the ranks
// of the same answer, and is left out where Dispatch gives an order. `unread` keeps its meaning: the daemon
// holds no decision that it may use.
// Why: a daemon now starts while Dispatch can read no order, so whoever reads the line must see what ordered
// it. Every reader of `admission.rank` leaves out a key that it does not know, so no caller's body is narrowed.
const rankWithoutAnOrderContract = 20270101202639

func init() {
	registerEntry(contractEntry{id: rankWithoutAnOrderContract, slug: "rank-without-an-order"})
}
