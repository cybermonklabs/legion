package api

// 20261205113131 operator-claims-page: dispatch://INFRA-7786 R1 -- `GET /legion/v1/operator/claims`
// reads only the claims a request names. It takes `token=<token>` (that claim of the daemon's
// project, or none), `issue=<KEY>` (that issue's claims, in any state), or a keyset page: `limit`,
// from 1 to 1,000 claims, and `after=<token>`, the claims whose tokens sort after it in byte order,
// the order the list answers in. Its answer (`api.OperatorClaims`) gains `next`
// (`OperatorClaims.Next`), the token of a page's last claim where more claims follow, which the next
// page's `after` names; the last page, and every answer that is no page, carry none. A request that
// names a token or an issue beside another parameter, or a limit outside 1 to 1,000, is refused
// 400 with its reason.
//
// The daemon read every claim of the database for each request of the list before, and filtered
// the project's in Go; at the agents' load that read was the largest cost of the database's claims
// statements. Now each form reads its own claims through an index, and the request with no
// parameter reads the project's claims in one statement.
//
// The skew is safe in both directions. A request with no parameter, as each tool of an earlier
// release sends, is answered every claim of the project with no `next`, as before. A tool of this
// entry (`legion claims list`, `retry --failed` and `legion state`'s suspenders) asks for pages
// and reads them to the first answer with no `next`, so against a daemon of an earlier release,
// which ignores the parameters and answers the whole list with no `next`, it reads that one answer
// and stops. `legion claims suspend` polls `token=` and keeps that one claim of the answer, which
// a daemon that ignores the parameter answers among all the others. No shape of
// `GET /legion/v1/state` moves, and the entry adds no row to a table the daemon serves from.
const operatorClaimsPageContract = 20261205113131

func init() {
	registerEntry(contractEntry{id: operatorClaimsPageContract, slug: "operator-claims-page"})
}
