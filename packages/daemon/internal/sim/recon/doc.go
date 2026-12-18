// Package recon rebuilds repository facts by undoing an organization's audit log against grants and branch protections read at collection time.
// It performs no I/O.
// A reviewer's current effective permission is not evidence of that reviewer's historical grants.
//
// Callers supply complete collection-time inputs and the owner's complete audit history from From through To.
// Results cover half-open spans [From, To); an event takes effect at its timestamp.
// Entries before From are ignored, entries after To are refused, and timestamp ties retain input order, which the backward reconstruction undoes in reverse.
// Unknown or incomplete changes leave the affected subject unread before them.
// An unread result contains no guessed level or check contexts.
//
// Permission models the maximum direct, organization and inherited team grant.
// An installed App supplies write only when it has contents: write and its repository selection is known to reach the repository.
// A selected installation's membership is known only from an audit entry naming that repository within that installation's lifetime.
// The latest such entry supplies its collection-time membership.
// Other App permission sets do not establish a reviewer level and stay unread.
// Organization base changes use old_default_repository_permission.
// App version updates restore each permission's old level, the "old" member of its value in permissions_upgraded, permissions_downgraded or permissions_removed, over permissions_unchanged and drop permissions_added.
// GitHub may omit an empty change map, and may write a change as a bare level string, as an upgrade's new level alone; a permission whose change has no old value is left out of the previous set, and only a contents change without an old value leaves the App's level unread.
//
// RequiredChecks unions classic protection with active rulesets.
// Ref patterns support literals, * within one path component, ** across slashes, ~ALL and ~DEFAULT_BRANCH; exclusions override inclusions.
// A whole **/ component also matches zero directories.
// Character classes, ?, braces, escapes and other ~ tokens are unsupported.
// Organization rulesets also need a readable repository_name or repository_id condition; unsupported conditions leave applicability unread.
// The repository_name protected flag controls rename protection, not include/exclude matching.
// A missing ref_name condition stays unread rather than assuming universal branch scope.
// Conditions without audit ids can be placed by a unique match of their complete new parameters.
// Protection create, destroy, update and update_required_status_checks events are reversible when old_required_status_checks explicitly records null or an object containing contexts and/or checks.
// Bypass actors do not change the union of required-check contexts.
package recon
