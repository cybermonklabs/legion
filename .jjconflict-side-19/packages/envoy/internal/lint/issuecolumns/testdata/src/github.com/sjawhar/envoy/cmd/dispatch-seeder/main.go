// Command dispatch-seeder is a directory whose name starts as the seeding tool's does, which is no
// writer.
package main

func main() {
	exec := func(string, ...any) {}
	exec("update issues set labels = $2 where key = $1") // want `^issuecolumns: cmd/dispatch-seeder/main\.go writes an issue's status, labels or parent`
}
