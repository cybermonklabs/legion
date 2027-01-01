package delivery

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	mergeBotSettingPart       = "merge_bot"
	operatorStopReasonMax     = 500
	operatorStopsTokenList    = "merge-bot-stops"
	mergeBotStopsUnconfigured = "this Dispatch holds no merge bot records"
)

type settingsQuery struct {
	Include []string `query:"include" enum:"merge_bot"`
}

type settingsAnswer struct {
	MergeBot map[string]mergeBotSetting `json:"merge_bot,omitzero" description:"The stop of the merge bot's landings by owner/name in lower case: where the read names include=merge_bot, in each repository that the merge window serves in this Dispatch; in the answer of a write of merge_bot, in each repository that the write names, as the write left it. Absent for a restricted member."`
}

type mergeBotSetting struct {
	Stopped   bool          `json:"stopped" description:"True while an operator's stop stands: the merge bot then posts no merge-bot success and sends no merge call in the repository."`
	Reason    *string       `json:"reason" description:"Why the last change stopped or resumed the landings, in its operator's words; null where nobody ever stopped them."`
	UpdatedBy *model.Actor  `json:"updated_by" description:"Who made the last change, the stop or the resume; null where nobody ever stopped the landings."`
	UpdatedAt *time.Time    `json:"updated_at" description:"When the last change was made, by the database's clock; null where nobody ever stopped the landings."`
	Removed   *removedSends `json:"removed_sends" description:"The send records that a stop's confirmation reported and removed while the last change was the repository's latest; null where it removed none. Each removed send may have reached GitHub: check the repository's pull requests there."`
}

type removedSends struct {
	Unanswered int       `json:"unanswered" description:"Records of merge calls or merge-bot posts that returned after their time ran out, so GitHub may have taken them."`
	Gone       int       `json:"gone" description:"Records of merge calls or merge-bot posts whose server process left the process registry before they settled."`
	LastAt     time.Time `json:"last_removed_at" description:"When a stop last removed such records, by the database's clock."`
}

func removedSendsOf(removed mergebot.OperatorStopRemoval) *removedSends {
	if removed.At.IsZero() {
		return nil
	}
	return &removedSends{Unanswered: removed.Unanswered, Gone: removed.Gone, LastAt: removed.At}
}

type settingsChangeInput struct {
	MergeBot map[string]mergeBotChange `json:"merge_bot" required:"true" description:"The stop of the merge bot's landings in each repository that it names by owner/name, in any case."`
}

type mergeBotChange struct {
	Stopped *bool   `json:"stopped" required:"true" description:"true stops the landings in the repository and false resumes them."`
	Reason  *string `json:"reason" required:"true" description:"Why, in the caller's words: 1 to 500 characters, also for a resume."`
}

var _ routing.JSONBodyValidator = (*settingsChangeInput)(nil)

func (input *settingsChangeInput) ValidateJSONBody(body []byte) error {
	if len(input.MergeBot) == 0 {
		return core.Errorf(apicode.InvalidInput, "merge_bot names no repository: give {\"<owner/name>\": {\"stopped\": true or false, \"reason\": \"...\"}}")
	}
	parts, err := distinctSettingsMembers(body, "settings")
	if err != nil {
		return err
	}
	var repos []core.BodyMember
	for _, part := range parts {
		if strings.EqualFold(part.Name, mergeBotSettingPart) {
			repos, err = distinctSettingsMembers(part.Value, mergeBotSettingPart)
			if err != nil {
				return err
			}
			break
		}
	}
	for _, repo := range repos {
		key := repo.Name
		change, member := input.MergeBot[key], "merge_bot."+key
		if _, _, err := checkkit.ParseSourceRepo(key); err != nil {
			return core.Errorf(apicode.InvalidInput, "%s names no repository: a key of merge_bot is owner/name", member)
		}
		if repo.Sent() {
			if _, err := distinctSettingsMembers(repo.Value, member); err != nil {
				return err
			}
		}
		switch reason := change.Reason; {
		case change.Stopped == nil:
			return core.Errorf(apicode.InvalidInput, "%s.stopped is missing: give true to stop the landings or false to resume them", member)
		case reason == nil || strings.TrimSpace(*reason) == "":
			return core.Errorf(apicode.InvalidInput, "%s.reason is missing: say why, also for a resume", member)
		case utf8.RuneCountInString(*reason) > operatorStopReasonMax:
			return core.Errorf(apicode.CapExceeded, "%s.reason holds %d characters, and it holds at most %d", member, utf8.RuneCountInString(*reason), operatorStopReasonMax)
		}
	}
	return nil
}

func distinctSettingsMembers(body []byte, object string) ([]core.BodyMember, error) {
	members, err := core.BodyMembers(body)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]string, len(members))
	for _, member := range members {
		name := strings.ToUpper(member.Name)
		if other, twice := seen[name]; twice {
			return nil, core.Errorf(apicode.InvalidInput, "%s.%s and %s.%s name the same member", object, other, object, member.Name)
		}
		seen[name] = member.Name
	}
	return members, nil
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	answer := settingsAnswer{}
	if slices.Contains(core.V2Query[settingsQuery](r).Include, mergeBotSettingPart) {
		viewer, err := s.RequestViewer(r.Context())
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !viewer.Restricted {
			if s.Deps.MergeBotStops == nil {
				core.WriteError(w, r, apicode.FeatureOff, mergeBotStopsUnconfigured)
				return
			}
			if answer.MergeBot, err = s.mergeBotSettings(r); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) patchSettings(w http.ResponseWriter, r *http.Request) {
	if s.Deps.MergeBotStops == nil {
		core.WriteError(w, r, apicode.FeatureOff, mergeBotStopsUnconfigured)
		return
	}
	operator, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	sent := core.V2Body[settingsChangeInput](r).MergeBot
	changes := make([]mergebotstore.OperatorStopChange, 0, len(sent))
	for _, key := range slices.Sorted(maps.Keys(sent)) {
		owner, name, err := checkkit.ParseSourceRepo(key)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidInput, fmt.Sprintf("merge_bot.%s names no repository: a key of merge_bot is owner/name", key))
			return
		}
		repo := owner + "/" + name
		if !slices.Contains(s.Deps.MergeWindowRepos, repo) {
			core.WriteError(w, r, apicode.InvalidInput, fmt.Sprintf("merge_bot.%s: the merge window of this Dispatch does not serve %s; it serves %s",
				key, repo, servedRepos(s.Deps.MergeWindowRepos)))
			return
		}
		if slices.ContainsFunc(changes, func(change mergebotstore.OperatorStopChange) bool { return change.Repo == repo }) {
			core.WriteError(w, r, apicode.InvalidInput, fmt.Sprintf("merge_bot.%s names %s, which another key of merge_bot names too", key, repo))
			return
		}
		changes = append(changes, mergebotstore.OperatorStopChange{Repo: repo, Stopped: *sent[key].Stopped, Reason: *sent[key].Reason})
	}
	stops, _, err := s.Deps.MergeBotStops.SetOperatorStops(r.Context(), operator, changes)
	if unconfirmed := (*mergebotstore.OperatorStopsUnconfirmed)(nil); errors.As(err, &unconfirmed) {
		core.WriteError(w, r, apicode.MergeBotStopUnconfirmed, unconfirmedStopMessage(unconfirmed))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, settingsAnswer{MergeBot: mergeBotSettingsOf(stops)})
}

func unconfirmedStopMessage(outcome *mergebotstore.OperatorStopsUnconfirmed) string {
	var reasons []string
	for _, reason := range []struct {
		count int
		label string
	}{
		{outcome.Pending, "pending send record"},
		{outcome.Unanswered, "unanswered send record"},
		{outcome.Gone, "gone send record"},
		{outcome.EarlierBuilds, "earlier build"},
	} {
		if reason.count == 0 {
			continue
		}
		label := reason.label
		if reason.count != 1 {
			label += "s"
		}
		reasons = append(reasons, fmt.Sprintf("%d %s", reason.count, label))
	}
	if outcome.Unread {
		reasons = append(reasons, "send records or the process registry unread")
	}
	if outcome.Removed {
		reasons = append(reasons, "send records removed by another stop")
	}
	if outcome.Ended {
		reasons = append(reasons, "request ended before confirmation")
	}
	return fmt.Sprintf("Dispatch saved the stop of %s. Confirmation failed (%s). "+
		"Read GET /api/v2/settings?include=merge_bot for the current settings. "+
		"Check GET /api/v2/merge-bot/journal?repo=<owner/name>&day=<YYYY-MM-DD UTC> and GitHub for sends. "+
		"Send a stop request with a new Idempotency-Key to check again.", checkkit.JoinAnd(outcome.Repos), strings.Join(reasons, ", "))
}

func servedRepos(repos []string) string {
	if len(repos) == 0 {
		return "no repository"
	}
	return checkkit.JoinAnd(repos)
}

func (s *Server) mergeBotSettings(r *http.Request) (map[string]mergeBotSetting, error) {
	stops, err := s.Deps.MergeBotStops.OperatorStops(r.Context(), s.Deps.MergeWindowRepos)
	if err != nil {
		return nil, err
	}
	return mergeBotSettingsOf(stops), nil
}

func mergeBotSettingsOf(stops []mergebot.OperatorStop) map[string]mergeBotSetting {
	settings := make(map[string]mergeBotSetting, len(stops))
	for _, stop := range stops {
		settings[stop.Repo] = mergeBotSettingOf(stop)
	}
	return settings
}

func mergeBotSettingOf(stop mergebot.OperatorStop) mergeBotSetting {
	setting := mergeBotSetting{Stopped: stop.Stopped, Removed: removedSendsOf(stop.Removed)}
	if !stop.At.IsZero() {
		by, at, reason := stop.By, stop.At, stop.Reason
		setting.UpdatedBy, setting.UpdatedAt, setting.Reason = &by, &at, &reason
	}
	return setting
}

type mergeBotStopsQuery struct {
	Repo      string  `query:"repo"`
	Limit     int     `query:"limit"`
	PageToken *string `query:"page_token"`
}

type mergeBotStopRecords struct {
	Items []mergeBotStopRecord `json:"items"`
	Total int                  `json:"total" description:"How many stops match repo, or how many there are where the read names no repo."`
	Next  *string              `json:"next" description:"The address of the next page; null on the last page."`
}

type mergeBotStopRecord struct {
	ID            string        `json:"id"`
	Repo          string        `json:"repo" description:"owner/name in lower case."`
	StoppedBy     model.Actor   `json:"stopped_by"`
	Reason        string        `json:"reason" description:"Why the landings stopped, in the words of stopped_by."`
	StoppedAt     time.Time     `json:"stopped_at"`
	ClearedBy     *model.Actor  `json:"cleared_by" description:"Who resumed the landings; null while the stop stands."`
	ClearedAt     *time.Time    `json:"cleared_at" description:"When the landings resumed; null while the stop stands."`
	ClearedReason *string       `json:"cleared_reason" description:"Why the landings resumed, in the words of cleared_by; null while the stop stands."`
	Removed       *removedSends `json:"removed_sends" description:"The send records that a stop's confirmation reported and removed while this stop or its clearing was the repository's latest change; null where it removed none. Each removed send may have reached GitHub: check the repository's pull requests there."`
}

func (s *Server) getMergeBotStops(w http.ResponseWriter, r *http.Request) {
	if s.Deps.MergeBotStops == nil {
		core.WriteError(w, r, apicode.FeatureOff, mergeBotStopsUnconfigured)
		return
	}
	query := core.V2Query[mergeBotStopsQuery](r)
	repo := ""
	if query.Repo != "" {
		owner, name, err := checkkit.ParseSourceRepo(query.Repo)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidRepository, fmt.Sprintf(`repo must name a repository "owner/name" (got %q)`, query.Repo))
			return
		}
		repo = strings.ToLower(owner + "/" + name)
	}
	limit := query.Limit
	var after *mergebotstore.OperatorStopPlace
	if query.PageToken != nil {
		place, filter, ok := decodeOperatorStopPlace(*query.PageToken)
		switch {
		case !ok:
			core.WriteError(w, r, apicode.PageTokenInvalid, `page_token is no token of this list: follow next of the page before it as it is`)
			return
		case filter != operatorStopsFilter(repo):
			core.WriteError(w, r, apicode.PageTokenFilters, `page_token was made by a read with another repo: send the query of next as it is, or read the list with this repo from its first page`)
			return
		}
		after = &place
	}
	fetch := limit + 1
	if limit == 0 {
		fetch = 0
	}
	records, total, err := s.Deps.MergeBotStops.OperatorStopRecords(r.Context(), repo, after, fetch)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := mergeBotStopRecords{Items: make([]mergeBotStopRecord, 0, min(len(records), limit)), Total: total}
	if len(records) > limit {
		records = records[:limit]
		last := records[limit-1]
		next := continuation.NextTarget(r.URL.EscapedPath(), r.URL.Query(),
			encodeOperatorStopPlace(mergebotstore.OperatorStopPlace{StoppedAt: last.StoppedAt, ID: last.ID}, operatorStopsFilter(repo)))
		answer.Next = &next
	}
	for _, record := range records {
		answer.Items = append(answer.Items, mergeBotStopRecord{
			ID: record.ID, Repo: record.Repo, StoppedBy: record.StoppedBy, Reason: record.Reason, StoppedAt: record.StoppedAt,
			ClearedBy: record.ClearedBy, ClearedAt: record.ClearedAt, ClearedReason: record.ClearedReason,
			Removed: removedSendsOf(record.Removed),
		})
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func operatorStopsFilter(repo string) string {
	digest := sha256.Sum256([]byte("repo=" + repo))
	return hex.EncodeToString(digest[:8])
}

func encodeOperatorStopPlace(place mergebotstore.OperatorStopPlace, filter string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Join([]string{
		operatorStopsTokenList, filter, place.StoppedAt.UTC().Format(time.RFC3339Nano), place.ID}, " ")))
}

func decodeOperatorStopPlace(token string) (place mergebotstore.OperatorStopPlace, filter string, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return mergebotstore.OperatorStopPlace{}, "", false
	}
	parts := strings.Split(string(raw), " ")
	if len(parts) != 4 || parts[0] != operatorStopsTokenList || len(parts[1]) != 16 || strings.Trim(parts[1], "0123456789abcdef") != "" {
		return mergebotstore.OperatorStopPlace{}, "", false
	}
	stoppedAt, err := time.Parse(time.RFC3339Nano, parts[2])
	if err != nil {
		return mergebotstore.OperatorStopPlace{}, "", false
	}
	id, err := uuid.Parse(parts[3])
	if err != nil || id.String() != parts[3] {
		return mergebotstore.OperatorStopPlace{}, "", false
	}
	return mergebotstore.OperatorStopPlace{StoppedAt: stoppedAt, ID: parts[3]}, parts[1], true
}
