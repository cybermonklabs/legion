package contracts

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func ControllerFeedPayloadDigest(payload string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
}

// DispatchControllerFeedManifest replaces a full controller feed with its quiet Dispatch reference.
// The boolean identifies a controller feed even when its manifest cannot be made.
func DispatchControllerFeedManifest(item Envelope) (Envelope, bool, error) {
	if item.Source != "dispatch" {
		return item, false, nil
	}
	var event map[string]json.RawMessage
	if json.Unmarshal([]byte(item.Payload), &event) != nil || string(event["type"]) != `"controller.feed"` {
		return item, false, nil
	}
	var feed struct {
		ID      int64  `json:"id"`
		Project string `json:"project"`
		Actor   struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
		Payload struct {
			Project string            `json:"project"`
			Changes []json.RawMessage `json:"changes"`
			Text    string            `json:"text"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &feed); err != nil {
		return item, true, fmt.Errorf("decode controller feed %q: %w", item.EventID, err)
	}
	sourceID := strconv.FormatInt(feed.ID, 10)
	role := ControllerRoleToken(strings.ToLower(feed.Project))
	topic, _ := CanonicalTopic(item.Topic)
	if feed.ID <= 0 || item.SourceEventID != sourceID || item.EventID != "dispatch-"+sourceID ||
		feed.Project == "" || feed.Payload.Project != feed.Project ||
		topic != RoleSubject(RoleProject(role), role) ||
		feed.Actor.Kind != "system" || feed.Actor.ID != "controller-feed" ||
		len(feed.Payload.Changes) == 0 || feed.Payload.Text == "" {
		return item, true, fmt.Errorf("controller feed %q has no valid manifest", item.EventID)
	}
	type parts struct {
		Changes      int    `json:"changes"`
		TextBytes    int    `json:"text_bytes"`
		SourceSHA256 string `json:"source_sha256"`
	}
	event["payload"], _ = json.Marshal(struct {
		Project string `json:"project"`
		Parts   parts  `json:"parts"`
	}{Project: feed.Project, Parts: parts{
		Changes: len(feed.Payload.Changes), TextBytes: len(feed.Payload.Text),
		SourceSHA256: ControllerFeedPayloadDigest(item.Payload),
	}})
	event["quiet"] = json.RawMessage("true")
	encoded, err := json.Marshal(event)
	if err != nil {
		return item, true, fmt.Errorf("encode controller feed %q manifest: %w", item.EventID, err)
	}
	item.Payload = string(encoded)
	return item, true, nil
}
