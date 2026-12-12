// The fixture of checkBaseStateWriters with a second writer of pull_requests.state.
package main

import "example.test/basestate/internal/record"

func main() {
	var records record.Postgres
	_ = records.SetPullRequestState(nil, nil, "acme/widgets", 7, "closed")
}
