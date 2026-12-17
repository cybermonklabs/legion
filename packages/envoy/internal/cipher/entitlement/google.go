package entitlement

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/redirects"
)

// answerLimit is the most of an answer a call reads: a page of 500 memberships is a few hundred
// kilobytes, and a user or a channel a few hundred bytes.
const answerLimit = 1 << 20

// serviceAccountSuffix ends the address of every Google service account. Cloud Identity can list
// one as a USER member: the account that creates a group is its OWNER.
const serviceAccountSuffix = ".iam.gserviceaccount.com"

// endDateLayout is the form of a Directory DATE attribute.
const endDateLayout = "2006-01-02"

// groupName is the resource name groups.lookup answers, which the memberships path is built from
// as written.
var groupName = regexp.MustCompile(`^groups/[A-Za-z0-9_-]{1,128}$`)

var (
	errCloudIdentityAnswer = errors.New("Cloud Identity answered no group or page of memberships")
	errDirectoryAnswer     = errors.New("the Directory answered no user")
	errReportsAnswer       = errors.New("the Reports API answered no channel")
)

// member is one person's direct membership of one group, as the last read of the group found it.
type member struct {
	// ends is whether the membership ends, at endsAt: its MEMBER role's expiry, or the midnight
	// UTC of the group's end attribute.
	ends   bool
	endsAt time.Time
	// endMissing marks a member of a group with an end attribute who has neither.
	endMissing bool
}

// liveAt reports whether the membership has not ended at now: it ends at its end's instant.
func (m member) liveAt(now time.Time) bool { return !m.ends || now.Before(m.endsAt) }

// readGroup reads every direct member of group: the people among its memberships with their end,
// and, for a group with an end attribute, each such member's attribute where the membership has
// no expiry. A failed call or an answer it cannot read fails the whole read.
func (v *View) readGroup(ctx context.Context, group string) (map[string]member, error) {
	ctx, cancel := v.clock.WithTimeout(ctx, readTimeout)
	defer cancel()
	token, err := v.cfg.Source.Token()
	if err != nil {
		return nil, err
	}
	name, err := v.lookup(ctx, token, group)
	if err != nil {
		return nil, err
	}
	members := map[string]member{}
	query := url.Values{"view": {"FULL"}, "pageSize": {"500"}}
	for {
		payload, err := v.call(ctx, token, http.MethodGet, v.cloudIdentityURL+"/v1/"+name+"/memberships?"+query.Encode(), nil, "Cloud Identity")
		if err != nil {
			return nil, err
		}
		var page struct {
			Memberships []struct {
				PreferredMemberKey struct {
					ID string `json:"id"`
				} `json:"preferredMemberKey"`
				Roles []struct {
					Name         string `json:"name"`
					ExpiryDetail struct {
						ExpireTime string `json:"expireTime"`
					} `json:"expiryDetail"`
				} `json:"roles"`
				Type string `json:"type"`
			} `json:"memberships"`
			NextPageToken string `json:"nextPageToken"`
		}
		if json.Unmarshal(payload, &page) != nil {
			return nil, errCloudIdentityAnswer
		}
		for _, m := range page.Memberships {
			login := record.CanonicalLogin(m.PreferredMemberKey.ID)
			if m.Type != "USER" || login == "" || strings.HasSuffix(login, serviceAccountSuffix) {
				continue
			}
			var found member
			for _, role := range m.Roles {
				if role.Name != "MEMBER" || role.ExpiryDetail.ExpireTime == "" {
					continue
				}
				end, err := time.Parse(time.RFC3339Nano, role.ExpiryDetail.ExpireTime)
				if err != nil {
					return nil, errCloudIdentityAnswer
				}
				found = member{ends: true, endsAt: end.UTC()}
			}
			members[login] = found
		}
		if page.NextPageToken == "" {
			break
		}
		query.Set("pageToken", page.NextPageToken)
	}
	attribute := v.endAttributes[group]
	if attribute.schema == "" {
		return members, nil
	}
	var unended []string
	for login, m := range members {
		if !m.ends {
			unended = append(unended, login)
		}
	}
	slices.Sort(unended)
	for _, login := range unended {
		end, found, err := v.endOf(ctx, token, login, attribute)
		if err != nil {
			return nil, err
		}
		if found {
			members[login] = member{ends: true, endsAt: end}
		} else {
			members[login] = member{endMissing: true}
		}
	}
	return members, nil
}

// lookup answers the resource name of the group whose address is group.
func (v *View) lookup(ctx context.Context, token *oauth2.Token, group string) (string, error) {
	query := url.Values{"groupKey.id": {group}}
	payload, err := v.call(ctx, token, http.MethodGet, v.cloudIdentityURL+"/v1/groups:lookup?"+query.Encode(), nil, "Cloud Identity")
	if err != nil {
		return "", err
	}
	var answer struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(payload, &answer) != nil || !groupName.MatchString(answer.Name) {
		return "", errCloudIdentityAnswer
	}
	return answer.Name, nil
}

// endOf reads login's end attribute from the Directory: the midnight UTC of its date, and whether
// the user holds one. A user the Directory does not hold, or whose attribute is no date, holds
// none.
func (v *View) endOf(ctx context.Context, token *oauth2.Token, login string, attribute endAttribute) (time.Time, bool, error) {
	query := url.Values{"projection": {"custom"}, "customFieldMask": {attribute.schema}}
	payload, err := v.call(ctx, token, http.MethodGet, v.directoryURL+"/admin/directory/v1/users/"+url.PathEscape(login)+"?"+query.Encode(), nil, "the Directory")
	var refusal *googleRefusal
	if errors.As(err, &refusal) && refusal.code == http.StatusNotFound {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	var user struct {
		CustomSchemas map[string]map[string]json.RawMessage `json:"customSchemas"`
	}
	if json.Unmarshal(payload, &user) != nil {
		return time.Time{}, false, errDirectoryAnswer
	}
	var date string
	if json.Unmarshal(user.CustomSchemas[attribute.schema][attribute.field], &date) != nil {
		return time.Time{}, false, nil
	}
	end, err := time.ParseInLocation(endDateLayout, date, time.UTC)
	if err != nil {
		return time.Time{}, false, nil
	}
	return end, true, nil
}

// channel is one Reports API notification channel: live from its watch until its expiration.
type channel struct {
	id, resourceID string
	expiration     time.Time
}

// watch opens a channel for application's activities that pushes to the receiver, for
// ChannelLife from now.
func (v *View) watch(ctx context.Context, application string) (channel, error) {
	ctx, cancel := v.clock.WithTimeout(ctx, callTimeout)
	defer cancel()
	token, err := v.cfg.Source.Token()
	if err != nil {
		return channel{}, err
	}
	var id [16]byte
	_, _ = rand.Read(id[:])
	body, _ := json.Marshal(map[string]string{
		"id":         "entitlement-" + application + "-" + hex.EncodeToString(id[:]),
		"type":       "web_hook",
		"address":    v.cfg.ReceiverURL,
		"token":      v.cfg.ChannelToken,
		"expiration": strconv.FormatInt(v.clock.Now().Add(ChannelLife).UnixMilli(), 10),
	})
	endpoint := v.directoryURL + "/admin/reports/v1/activity/users/all/applications/" + application + "/watch"
	payload, err := v.call(ctx, token, http.MethodPost, endpoint, body, "the Reports API")
	if err != nil {
		return channel{}, err
	}
	var answer struct {
		ID         string `json:"id"`
		ResourceID string `json:"resourceId"`
		Expiration string `json:"expiration"`
	}
	if json.Unmarshal(payload, &answer) != nil || answer.ID == "" || answer.ResourceID == "" {
		return channel{}, errReportsAnswer
	}
	ms, err := strconv.ParseInt(answer.Expiration, 10, 64)
	if err != nil {
		return channel{}, errReportsAnswer
	}
	return channel{id: answer.ID, resourceID: answer.ResourceID, expiration: time.UnixMilli(ms).UTC()}, nil
}

// stop stops ch, so Google pushes nothing more on it.
func (v *View) stop(ctx context.Context, ch channel) error {
	ctx, cancel := v.clock.WithTimeout(ctx, callTimeout)
	defer cancel()
	token, err := v.cfg.Source.Token()
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"id": ch.id, "resourceId": ch.resourceID})
	_, err = v.call(ctx, token, http.MethodPost, v.directoryURL+"/admin/reports_v1/channels/stop", body, "the Reports API")
	return err
}

// call sends one request carrying token and answers the body of a 2xx, and a *googleRefusal
// naming who answered otherwise. It follows no redirect (redirects.Refused): the request carries
// a token, which no 3xx may take anywhere. A call that fails is named by its class alone
// (secrets.TransportFailure), since Go's client can quote a malformed status line. An answer past
// answerLimit is refused rather than read in part.
func (v *View) call(ctx context.Context, token *oauth2.Token, method, endpoint string, body []byte, who string) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", who, err)
	}
	token.SetAuthHeader(request)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := redirects.Refused(v.client).Do(request)
	if err != nil {
		return nil, fmt.Errorf("%s %s", who, secrets.TransportFailure(ctx, err))
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, answerLimit+1))
	if err != nil {
		return nil, fmt.Errorf("%s %s", who, secrets.TransportFailure(ctx, err))
	}
	if len(payload) > answerLimit {
		return nil, fmt.Errorf("%s answered more than %d bytes", who, answerLimit)
	}
	if response.StatusCode/100 != 2 {
		return nil, refusalOf(who, response.StatusCode, payload)
	}
	return payload, nil
}

// googleRefusal is a Google endpoint's answer other than 2xx: who answered, the status, and
// Google's own status and reason where its body names them. Its text holds no body beyond them.
type googleRefusal struct {
	who            string
	code           int
	status, reason string
}

func (e *googleRefusal) Error() string {
	text := fmt.Sprintf("%s answered %d", e.who, e.code)
	for _, word := range []string{e.status, e.reason} {
		if word != "" && !strings.Contains(text, word) {
			text += " " + word
		}
	}
	return text
}

// googleWord is the form of a status or reason Google answers (PERMISSION_DENIED,
// ACCESS_TOKEN_SCOPE_INSUFFICIENT, notFound): a word that is not one is left out of the refusal,
// since a body that is not Google's could put anything there.
var googleWord = regexp.MustCompile(`^[A-Za-z0-9_.]{1,64}$`)

// refusalOf reads Google's status and reason from an error body: the reason of its ErrorInfo
// detail, as Cloud Identity and the Reports API name it, and else the first of its errors, as the
// Directory API names them.
func refusalOf(who string, code int, body []byte) *googleRefusal {
	refusal := &googleRefusal{who: who, code: code}
	var answer struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				Type   string `json:"@type"`
				Reason string `json:"reason"`
			} `json:"details"`
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return refusal
	}
	if googleWord.MatchString(answer.Error.Status) {
		refusal.status = answer.Error.Status
	}
	var reasons []string
	for _, detail := range answer.Error.Details {
		if strings.HasSuffix(detail.Type, "google.rpc.ErrorInfo") {
			reasons = append(reasons, detail.Reason)
		}
	}
	for _, e := range answer.Error.Errors {
		reasons = append(reasons, e.Reason)
	}
	for _, reason := range reasons {
		if googleWord.MatchString(reason) {
			refusal.reason = reason
			break
		}
	}
	return refusal
}
