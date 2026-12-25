package migrations

import "strings"

// AddsColumnsOnly reports whether a migration only widens the schema: it adds a column, and it
// drops no column, table or index and renames nothing. A test that builds the database of an
// earlier release seeds it through today's record store, which names every column every later
// migration added, so such a test applies the widening migrations above its release beside its
// own. A widening migration that the earlier release has no table for cannot be applied, and is
// left out with the table it would widen.
func AddsColumnsOnly(migration Migration) bool {
	statements := strings.ToLower(withoutComments(migration.SQL))
	if !strings.Contains(statements, "add column") {
		return false
	}
	for _, refused := range []string{"drop column", "drop table", "drop index", "rename"} {
		if strings.Contains(statements, refused) {
			return false
		}
	}
	return true
}

func withoutComments(sql string) string {
	var kept []string
	for line := range strings.SplitSeq(sql, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}
