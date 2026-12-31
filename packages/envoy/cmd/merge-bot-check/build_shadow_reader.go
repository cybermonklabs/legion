package main

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// readShadowRecordEvidence reads what the record's groups, its planted fault and its reader are
// judged against: GitHub's pull request of each member a stage-mode staging of the window tested
// (a member of the record that none tested fails without one), the merge commit of each one that
// the record and GitHub give as merged, the planted
// fault's comment, the comments of --record-issue that name a version of --record-artifact, and
// GitHub's releases.
func (c *apiClient) readShadowRecordEvidence(ctx context.Context, r *buildShadowRecord, w shadowWindow) error {
	numbers, merged := map[int]bool{}, map[int]bool{}
	for _, g := range r.Session.Groups {
		for _, m := range g.Members {
			merged[m.Number] = merged[m.Number] || m.Merged
		}
	}
	for _, s := range w.stage {
		for _, m := range s.Members {
			numbers[m.Number] = true
		}
	}
	r.Pulls, r.Commits = []shadowPull{}, []shadowCommit{}
	for _, n := range slices.Sorted(maps.Keys(numbers)) {
		p, err := c.shadowPull(ctx, r.Repo, n)
		if err != nil {
			return err
		}
		r.Pulls = append(r.Pulls, p)
	}
	read := map[string]bool{}
	for _, p := range r.Pulls {
		if !p.Merged || !merged[p.Number] || p.MergeCommitSHA == nil || *p.MergeCommitSHA == "" || read[*p.MergeCommitSHA] {
			continue
		}
		read[*p.MergeCommitSHA] = true
		commit, err := c.shadowCommit(ctx, r.Repo, *p.MergeCommitSHA)
		if err != nil {
			return err
		}
		r.Commits = append(r.Commits, commit)
	}
	if p := r.Session.Planted; p != nil && p.Comment != "" {
		comment, err := c.plantedComment(ctx, p.Comment)
		if err != nil {
			return fmt.Errorf("the planted fault's comment %s was not read: %w", p.Comment, err)
		}
		r.PlantedComment = &comment
	}
	var err error
	if r.ReaderComments, err = c.readerComments(ctx, r.RecordIssue, r.RecordArtifact); err != nil {
		return err
	}
	r.Releases, err = c.shadowReleases(ctx, r.Repo)
	return err
}

func (c *apiClient) shadowPull(ctx context.Context, repo string, number int) (shadowPull, error) {
	source := fmt.Sprintf("GitHub pull request #%d", number)
	b, _, err := c.request(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), nil)
	if err != nil {
		return shadowPull{}, err
	}
	p, g := decodeStrict[shadowPull](source, b, false)
	switch {
	case len(g) != 0:
		return shadowPull{}, buildReadError(g)
	case p.Number != number:
		return shadowPull{}, fmt.Errorf("%s: GitHub answered with #%d", source, p.Number)
	}
	return p, nil
}

func (c *apiClient) shadowCommit(ctx context.Context, repo, sha string) (shadowCommit, error) {
	source := "GitHub commit " + sha
	b, _, err := c.request(ctx, http.MethodGet, "/repos/"+repo+"/git/commits/"+url.PathEscape(sha), nil)
	if err != nil {
		return shadowCommit{}, err
	}
	commit, g := decodeStrict[shadowCommit](source, b, false)
	switch {
	case len(g) != 0:
		return shadowCommit{}, buildReadError(g)
	case commit.SHA != sha:
		return shadowCommit{}, fmt.Errorf("%s: GitHub answered with commit %s", source, commit.SHA)
	}
	return commit, nil
}

// readDispatchBody reads a Dispatch answer whole, up to the input limit.
func readDispatchBody(name string, body io.Reader, keep *[]byte) error {
	b, err := io.ReadAll(io.LimitReader(body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: response unreadable", name)
	}
	*keep = b
	return nil
}

// plantedComment reads a Dispatch comment by its ID, as GET /api/v2/comments/{id} gives it.
func (c *apiClient) plantedComment(ctx context.Context, id string) (shadowComment, error) {
	name := "comment " + id
	var b []byte
	if err := c.dispatchAnswer(ctx, "/api/v2/comments/"+url.PathEscape(id), name, url.Values{}, func(body io.Reader) error {
		return readDispatchBody(name, body, &b)
	}); err != nil {
		return shadowComment{}, err
	}
	comment, g := decodeStrict[shadowComment]("Dispatch "+name, b, false)
	switch {
	case len(g) != 0:
		return shadowComment{}, buildReadError(g)
	case comment.ID != id:
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return shadowComment{}, fmt.Errorf("Dispatch %s: Dispatch answered with comment %s", name, comment.ID)
	}
	return comment, nil
}

// readerComments lists the comments of issue, a page of up to 200 at a time from offset 0 until
// the issue's total, and keeps each one whose body names a version of artifact, <artifact>@v<N>.
func (c *apiClient) readerComments(ctx context.Context, issue, artifact string) ([]shadowComment, error) {
	name := "comments of " + issue
	kept := []shadowComment{}
	for offset, total := 0, -1; total < 0 || offset < total; {
		var b []byte
		query := url.Values{"limit": {"200"}, "offset": {strconv.Itoa(offset)}}
		if err := c.dispatchAnswer(ctx, "/api/v2/issues/"+url.PathEscape(issue)+"/comments", name, query, func(body io.Reader) error {
			return readDispatchBody(name, body, &b)
		}); err != nil {
			return nil, err
		}
		page, g := decodeStrict[struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}]("Dispatch "+name, b, false)
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		if len(page.Items) == 0 {
			if offset < page.Total {
				//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
				return nil, fmt.Errorf("Dispatch %s: the page at offset %d is empty, but the list holds %d", name, offset, page.Total)
			}
			break
		}
		for i, raw := range page.Items {
			comment, g := decodeStrict[shadowComment]("Dispatch "+name, raw, false)
			if len(g) != 0 {
				return nil, buildReadError(g.under(fmt.Sprintf("items[%d]", offset+i)))
			}
			if len(shadowArtifactVersions(comment.Body, artifact)) > 0 {
				kept = append(kept, comment)
			}
		}
		offset, total = offset+len(page.Items), page.Total
	}
	return kept, nil
}

func (c *apiClient) shadowReleases(ctx context.Context, repo string) ([]shadowRelease, error) {
	pages, err := c.readListPages(ctx, listRead{source: "releases of " + repo}, "/repos/"+repo+"/releases")
	if err != nil {
		return nil, err
	}
	releases, g := listRows[shadowRelease](pages, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	return releases, nil
}

// shadowNameByte is a byte that can be part of an artifact's name.
func shadowNameByte(b byte) bool {
	return b == '-' || shadowWordByte(b)
}

func shadowWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// shadowArtifactVersions lists the versions of artifact that body names as <artifact>@v<N>, where
// the name is not the end of a longer name and the digits end the version.
func shadowArtifactVersions(body, artifact string) []int {
	var versions []int
	needle := artifact + "@v"
	for i := 0; artifact != ""; {
		k := strings.Index(body[i:], needle)
		if k < 0 {
			break
		}
		at := i + k
		i = at + len(needle)
		end := i
		for end < len(body) && body[end] >= '0' && body[end] <= '9' {
			end++
		}
		if at > 0 && shadowNameByte(body[at-1]) || end == i || !shadowVersionEnds(body, end) {
			continue
		}
		if n, err := strconv.Atoi(body[i:end]); err == nil {
			versions = append(versions, n)
		}
	}
	return versions
}

// shadowVersionEnds reports whether a version's digits end at end: the text ends there, or the
// next character is a space or a mark other than '-' and '_', or a '.' that no letter or digit
// follows. So "@v3." ends a sentence at v3, and "@v3.1", "@v3beta", "@v3_x" and "@v3-rc" name no
// version.
func shadowVersionEnds(body string, end int) bool {
	if end == len(body) {
		return true
	}
	r, size := utf8.DecodeRuneInString(body[end:])
	switch {
	case r == '.':
		if end+size == len(body) {
			return true
		}
		next, _ := utf8.DecodeRuneInString(body[end+size:])
		return !unicode.IsLetter(next) && !unicode.IsDigit(next)
	case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
		return false
	}
	return true
}

// shadowUnnamedStagings lists, once each and in the record's order, the stagings of the session's
// record that body does not name.
func shadowUnnamedStagings(body string, groups []shadowRecordGroup) []string {
	var ids []string
	for _, g := range groups {
		for _, s := range g.Stagings {
			if s.ID != "" && !strings.Contains(body, s.ID) && !slices.Contains(ids, s.ID) {
				ids = append(ids, s.ID)
			}
		}
	}
	return ids
}

// shadowStagingList names stagings, the first five and how many more.
func shadowStagingList(ids []string) string {
	switch {
	case len(ids) == 1:
		return "staging " + ids[0]
	case len(ids) <= 5:
		return "stagings " + strings.Join(ids, ", ")
	}
	return fmt.Sprintf("stagings %s and %d more", strings.Join(ids[:5], ", "), len(ids)-5)
}

// shadowNamesMember reports whether body names #number, not the start of a longer number.
func shadowNamesMember(body string, number int) bool {
	needle := "#" + strconv.Itoa(number)
	for i := 0; ; {
		k := strings.Index(body[i:], needle)
		if k < 0 {
			return false
		}
		end := i + k + len(needle)
		if end == len(body) || body[end] < '0' || body[end] > '9' {
			return true
		}
		i += k + 1
	}
}

// shadowNamesWord reports whether body holds word as a word of its own.
func shadowNamesWord(body, word string) bool {
	for i := 0; word != ""; {
		k := strings.Index(body[i:], word)
		if k < 0 {
			return false
		}
		at, end := i+k, i+k+len(word)
		if (at == 0 || !shadowWordByte(body[at-1])) && (end == len(body) || !shadowWordByte(body[end])) {
			return true
		}
		i = at + 1
	}
	return false
}

// shadowSessionStart is the start of a session whose ID is a UUIDv7: the time its first 48 bits
// give, in milliseconds since the Unix epoch.
func shadowSessionStart(id string) (time.Time, bool) {
	u, err := uuid.Parse(id)
	if err != nil || u.Version() != 7 || u.Variant() != uuid.RFC4122 {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(binary.BigEndian.Uint64(u[:8]) >> 16)).UTC(), true
}

func shadowTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// checkShadowPlanted holds the planted fault: its group is a stage-mode group of the window that
// does not count, the bot failed it with the cause the fault gives, and a comment on the record's
// issue from before the group started gives the member and the cause.
func checkShadowPlanted(out *result, r *buildShadowRecord, w shadowWindow, outcomes map[string]string, window string) {
	p := r.Session.Planted
	if p == nil {
		out.fail("the session's record names no planted fault")
		return
	}
	for _, field := range []struct {
		missing bool
		name    string
	}{{p.Staging == "", "staging"}, {p.Member <= 0, "member"}, {strings.TrimSpace(p.Cause) == "", "cause"}, {p.Comment == "", "comment"}} {
		if field.missing {
			out.fail("the session's record's planted fault gives no %s", field.name)
		}
	}
	if p.Staging == "" {
		return
	}
	stage := shadowStageIndex(w)
	if _, ok := stage[p.Staging]; !ok {
		if first, read := w.first[p.Staging]; read && first.StartedAt.Before(r.Since) {
			out.fail("the planted fault's group started before --since: its first staging %s started at %s, before %s",
				first.ID, shadowTime(first.StartedAt), shadowTime(r.Since))
			return
		}
		out.fail("the session's record names staging %s as the planted fault's, but the journal holds no stage-mode group %s on the build service %s", p.Staging, p.Staging, window)
		return
	}
	for _, g := range r.Session.Groups {
		if g.Counted && slices.ContainsFunc(g.Stagings, func(s shadowRecordStaging) bool { return s.ID == p.Staging }) {
			out.fail("the planted fault's group %s counts among the %d", p.Staging, shadowCountedGroups)
			break
		}
	}
	root := w.root[p.Staging]
	var group []shadowStaging
	for _, s := range w.stage {
		if w.root[s.ID] == root {
			group = append(group, s)
		}
	}
	slices.SortStableFunc(group, func(a, b shadowStaging) int { return a.StartedAt.Compare(b.StartedAt) })
	last := group[len(group)-1]
	switch outcomes[last.ID] {
	case "passed":
		out.fail("the bot passed the planted fault's group %s", p.Staging)
	case "":
		out.fail("the bot did not fail the planted fault's group %s: it has no accepted result before %s", p.Staging, shadowTime(r.Until))
	default:
		left := leftForOwnFailure(last)
		switch {
		case last.Verdict == "":
			out.unread("the journal holds no verdict of failed group %s, so the planted fault's cause cannot be compared", last.ID)
		case p.Member > 0 && strings.TrimSpace(p.Cause) != "" && (last.Verdict != p.Cause || !slices.Equal(slices.Compact(slices.Sorted(slices.Values(left))), []int{p.Member})):
			out.fail("the bot gave the planted fault's group %s the cause %s, not %s", p.Staging, shadowCause(last.Verdict, left), shadowCause(p.Cause, []int{p.Member}))
		}
	}
	if p.Comment != "" {
		checkShadowPlantedComment(out, r, p, w.first[p.Staging].StartedAt)
	}
}

// checkShadowPlantedComment holds the planted fault's comment: on the record's issue, not deleted,
// written and last edited before the group started, and naming the member and the cause.
func checkShadowPlantedComment(out *result, r *buildShadowRecord, p *shadowPlanted, start time.Time) {
	c := r.PlantedComment
	if c == nil || c.ID != p.Comment {
		out.unread("the planted fault's comment %s was not read", p.Comment)
		return
	}
	switch {
	case r.RecordIssue == "":
		out.unread("the record names no issue of the session's record (--record-issue)")
	case c.IssueKey == nil:
		out.fail("the planted fault's comment %s is on no issue, not on %s", c.ID, r.RecordIssue)
	case *c.IssueKey != r.RecordIssue:
		out.fail("the planted fault's comment %s is on %s, not on %s", c.ID, *c.IssueKey, r.RecordIssue)
	}
	if c.DeletedAt != nil {
		out.fail("the planted fault's comment %s is deleted", c.ID)
	}
	if !c.CreatedAt.Before(start) {
		out.fail("the planted fault's comment %s came at %s, not before its group %s started at %s", c.ID, shadowTime(c.CreatedAt), p.Staging, shadowTime(start))
	}
	if c.EditedAt != nil && !c.EditedAt.Before(start) {
		out.fail("the planted fault's comment %s was edited at %s, not before its group %s started at %s", c.ID, shadowTime(*c.EditedAt), p.Staging, shadowTime(start))
	}
	if p.Member > 0 && !shadowNamesMember(c.Body, p.Member) {
		out.fail("the planted fault's comment %s does not name #%d", c.ID, p.Member)
	}
	if cause := strings.TrimSpace(p.Cause); cause != "" && !shadowNamesWord(c.Body, cause) {
		out.fail("the planted fault's comment %s does not name the cause %s", c.ID, cause)
	}
}

// shadowRanGroups is the newest release that can have run the evidence's groups: the newest
// GitHub release, not a draft, published before the last stage-mode staging of the window ended.
type shadowRanGroups struct {
	end     time.Time
	last    shadowStaging
	release shadowRelease
	unread  string
}

func shadowNewestRelease(r *buildShadowRecord, w shadowWindow) shadowRanGroups {
	var ran shadowRanGroups
	for _, s := range w.stage {
		if s.EndedAt == nil {
			ran.unread = fmt.Sprintf("stage-mode staging %s has no end time, so the newest release before the last staging ended is unread", s.ID)
			return ran
		}
		if s.EndedAt.After(ran.end) {
			ran.end, ran.last = *s.EndedAt, s
		}
	}
	if r.Releases == nil {
		ran.unread = fmt.Sprintf("GitHub's releases of %s were not read", r.Repo)
		return ran
	}
	found := false
	for _, release := range r.Releases {
		if release.Draft || release.PublishedAt == nil || !release.PublishedAt.Before(ran.end) {
			continue
		}
		if !found || release.PublishedAt.After(*ran.release.PublishedAt) {
			ran.release, found = release, true
		}
	}
	if !found {
		ran.unread = fmt.Sprintf("GitHub lists no release of %s published before %s, when the last staging ended, so the release that ran the groups is unread", r.Repo, shadowTime(ran.end))
	}
	return ran
}

// checkShadowReader holds the reader: a comment on the record's issue names the version of the
// record the check reads, by a session Dispatch proves, whose UUIDv7 start is after the newest
// release that can have run a group of the evidence. Any one such comment passes, and the summary
// names it.
func checkShadowReader(out *result, r *buildShadowRecord, w shadowWindow) {
	source := r.SessionSource
	if source == nil || source.Version <= 0 || source.Issue == "" {
		out.unread("a --session file has no Dispatch version for a reader's comment to name")
		return
	}
	issue, artifact := cmp.Or(r.RecordIssue, source.Issue), cmp.Or(source.Artifact, r.RecordArtifact)
	if r.ReaderComments == nil {
		out.unread("the comments of %s were not read", issue)
		return
	}
	version := fmt.Sprintf("%s@v%d", artifact, source.Version)
	var readers []shadowComment
	older, olderVersion := "", 0
	for _, c := range r.ReaderComments {
		versions := shadowArtifactVersions(c.Body, artifact)
		if slices.Contains(versions, source.Version) {
			readers = append(readers, c)
			continue
		}
		for _, v := range versions {
			if v < source.Version && older == "" {
				older, olderVersion = c.ID, v
			}
		}
	}
	if len(readers) == 0 {
		if older != "" {
			out.fail("no reader's comment names %s: comment %s names %s@v%d, an older version of the record", version, older, artifact, olderVersion)
			return
		}
		out.fail("no reader's comment names %s", version)
		return
	}
	var ran *shadowRanGroups
	var faults, unread []string
	for _, c := range readers {
		start, isV7 := shadowSessionStart(c.Author.ID)
		switch {
		case c.DeletedAt != nil:
			faults = append(faults, fmt.Sprintf("the reader's comment %s is deleted", c.ID))
			continue
		case c.Author.Kind != "session":
			faults = append(faults, fmt.Sprintf("the reader's comment %s is by a %s, not a session", c.ID, c.Author.Kind))
			continue
		case !c.Author.Proven:
			faults = append(faults, fmt.Sprintf("the reader's comment %s is by session %s, which Dispatch does not prove", c.ID, c.Author.ID))
			continue
		case !isV7:
			faults = append(faults, fmt.Sprintf("the reader's comment %s is by session %s, which is no UUIDv7, so its start is unread", c.ID, c.Author.ID))
			continue
		}
		if ran == nil {
			newest := shadowNewestRelease(r, w)
			ran = &newest
		}
		if ran.unread != "" {
			unread = append(unread, ran.unread)
			continue
		}
		published := shadowTime(*ran.release.PublishedAt)
		if !start.After(*ran.release.PublishedAt) {
			faults = append(faults, fmt.Sprintf("the reader's session %s started at %s, before release %s (published %s), which can have run group %s",
				c.Author.ID, shadowTime(start), ran.release.Tag, published, ran.last.ID))
			continue
		}
		if unnamed := shadowUnnamedStagings(c.Body, r.Session.Groups); len(unnamed) > 0 {
			faults = append(faults, fmt.Sprintf("the reader's comment %s does not name %s of the session's record, so it does not show the reader checked their comparisons and causes",
				c.ID, shadowStagingList(unnamed)))
			continue
		}
		out.summary = append(out.summary, fmt.Sprintf("the reader's comment %s names %s: its session %s started at %s, after release %s (published %s), the newest before the last staging ended at %s",
			c.ID, version, c.Author.ID, shadowTime(start), ran.release.Tag, published, shadowTime(ran.end)))
		return
	}
	for _, fault := range faults {
		out.fail("%s", fault)
	}
	for _, line := range slices.Compact(unread) {
		out.unread("%s", line)
	}
}
