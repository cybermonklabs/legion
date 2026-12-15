// Command sight-measure times access.VisibleProjectsSQL, the one statement the sight gate runs to
// resolve a request's viewer, on a database dispatch-seed filled: for people who hold issues and
// for no person, as a browser and as an agent naming one project, first as the seed leaves the
// projects and then with its largest project made private, listing three of those people. It
// prints p50, p99 and the largest time of each case. A scratch measurement for INFRA-7414's E1.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

func main() {
	databaseURL := flag.String("database-url", "", "the seeded database")
	rounds := flag.Int("rounds", 2000, "statements timed in each case")
	flag.Parse()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, *databaseURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer pool.Close()
	var logins []string
	rows, err := pool.Query(ctx, `select email from people order by email limit 20`)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for rows.Next() {
		var login string
		if err := rows.Scan(&login); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		logins = append(logins, login)
	}
	rows.Close()
	var projects, issues int
	var largest string
	if err := pool.QueryRow(ctx, `select (select count(*) from projects), (select count(*) from issues),
		(select project_key from issues group by project_key order by count(*) desc limit 1)`).Scan(&projects, &issues, &largest); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("database: %d projects, %d issues, %d people sampled, largest project %s\n", projects, issues, len(logins), largest)
	if len(logins) == 0 {
		// The seed records no person: twenty logins of no person, whose viewer the statement
		// resolves through the same reads, stand in.
		for i := range 20 {
			logins = append(logins, fmt.Sprintf("measure-%02d@example.com", i))
		}
		for _, login := range logins {
			if _, err := pool.Exec(ctx, `insert into people (email) values ($1) on conflict (email) do nothing`, login); err != nil {
				fmt.Fprintln(os.Stderr, "record a stand-in person:", err)
				os.Exit(1)
			}
		}
		fmt.Println("the seed holds no person: 20 logins recorded as people stand in")
	}
	measure := func(name string) {
		cases := []struct {
			what   string
			agent  bool
			listed []string
		}{{"browser", false, nil}, {"agent naming one project", true, []string{largest}}}
		for _, c := range cases {
			var times []time.Duration
			for i := range *rounds {
				login := logins[i%len(logins)]
				person := &login
				if i%10 == 9 {
					person = nil
				}
				start := time.Now()
				var sees []string
				var restricted, anyPrivate, held bool
				if err := pool.QueryRow(ctx, access.VisibleProjectsSQL(), person, false, c.agent, c.listed).Scan(&sees, &restricted, &anyPrivate, &held); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(1)
				}
				times = append(times, time.Since(start))
			}
			sort.Slice(times, func(a, b int) bool { return times[a] < times[b] })
			at := func(q float64) time.Duration { return times[int(q*float64(len(times)-1))] }
			fmt.Printf("%s, %s: n=%d p50=%v p99=%v max=%v\n", name, c.what, len(times), at(0.50), at(0.99), times[len(times)-1])
		}
	}
	measure("no project private")
	if _, err := pool.Exec(ctx, `update projects set visibility = 'private', owner = lower($2) where key = $1`, largest, logins[0]); err != nil {
		fmt.Fprintln(os.Stderr, "make the largest project private:", err)
		os.Exit(1)
	}
	for _, login := range logins[:min(3, len(logins))] {
		if _, err := pool.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by) values ($1, 'person', lower($2), '{"kind":"system","id":"measure"}') on conflict do nothing`, largest, login); err != nil {
			fmt.Fprintln(os.Stderr, "list a person on the largest project:", err)
			os.Exit(1)
		}
	}
	measure(largest + " private, three people listed")
}
