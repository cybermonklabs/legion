package record

import "github.com/sjawhar/legion/daemon/internal/claim"

func sameStopSQL(one, other string) string {
	same := `(` + cutsSessionSQL(one) + ` and ` + cutsSessionSQL(other) + ` and ` + one + `.created_at = ` + other + `.created_at`
	for _, field := range []string{"tree", "reason"} {
		same += ` and coalesce(` + one + `.payload->>'` + field + `', '') = coalesce(` + other + `.payload->>'` + field + `', '')`
	}
	return same + ` and ` + supervisedClaimSQL(one) + ` <> ` + supervisedClaimSQL(other) + `) is true`
}

func cutsSessionSQL(row string) string {
	return row + `.kind = $3 and ` + row + `.payload->>'op' = 'end_session' and coalesce((` + row + `.payload->>'cutsTurn')::boolean, false)`
}

// LeadingEndsOfOneStop counts the first rows of an issue's lane that end different claims in one stop, so a lane may
// deliver them side by side. It is 1 when the first row is no such end. One transaction writes all rows of a stop,
// with its now() as their created_at, so the rows of two stops never count together. ClaimRow leases by the same rule.
func LeadingEndsOfOneStop(project string, rows []OutboxRow) int {
	first, ended, ok := cutSession(project, rows[0])
	if !ok {
		return 1
	}
	claims := map[claim.Token]bool{ended: true}
	for n, row := range rows[1:] {
		next, ended, ok := cutSession(project, row)
		if !ok || claims[ended] || !row.CreatedAt.Equal(rows[0].CreatedAt) || next.Tree != first.Tree || next.Reason != first.Reason {
			return n + 1
		}
		claims[ended] = true
	}
	return len(rows)
}

// EndedClaim is the claim whose session a stop's row ends, where the end cuts a turn off. It is false for any other row.
func EndedClaim(project string, row OutboxRow) (claim.Token, bool) {
	_, ended, ok := cutSession(project, row)
	return ended, ok
}

func cutSession(project string, row OutboxRow) (SuperviseRequest, claim.Token, bool) {
	if row.Kind != OutboxKindSupervise {
		return SuperviseRequest{}, "", false
	}
	payload, err := DecodeOutboxPayload(row)
	request, ok := payload.(SuperviseRequest)
	if err != nil || !ok || request.Op != "end_session" || !request.CutsTurn {
		return SuperviseRequest{}, "", false
	}
	token, err := ClaimOrOwn(project, row.Issue, request.Role, request.Claim)
	return request, token, err == nil
}
