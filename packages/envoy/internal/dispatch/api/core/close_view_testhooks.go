//go:build testhooks

package core

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// CloseViewStatementsForTest is the text of the statement that captureCloseView runs, once for
// each statement of delivery.CloseFactsStatement: the stored reads of a close decision. Each
// parameter is a placeholder that no value fills.
func CloseViewStatementsForTest() []string {
	next := 0
	param := func() string {
		next++
		return "$" + strconv.Itoa(next)
	}
	var statements []string
	for _, queries := range []delivery.CloseFactQueries{{}, {Edit: &delivery.CloseBasisEdit{}}} {
		facts, args := delivery.CloseFactsStatement("", queries)
		next = len(args)
		p := closeViewParams{verified: param()}
		p.heads = [2]string{param(), param()}
		p.repos = param()
		p.pulls = [4]string{param(), param(), param(), param()}
		p.marks = [5]string{param(), param(), param(), param(), param()}
		p.deployRepos = param()
		p.requested = [2]string{param(), param()}
		statements = append(statements, closeViewStatement(facts, p))
	}
	return statements
}
