package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
)

const GithubLaneControlKind = "lane_control"

const (
	CILaneControlOwner = "_lane"
	CILaneControlRepo  = "_control"
)

const CILaneControlSource = "dispatch-ci-control"

func CILaneControlSubject() string {
	return GithubCIRepairSubject(CILaneControlOwner, CILaneControlRepo)
}

const (
	LaneActivate = "activate"
	LaneSuspend  = "suspend"
)

type CILaneControl struct {
	Kind       string        `json:"kind"`
	Op         string        `json:"op"`
	Generation int64         `json:"generation"`
	ID         string        `json:"id"`
	Evidence   *LaneEvidence `json:"evidence,omitempty"`
}

type LaneEvidence struct {
	ObservedAt time.Time      `json:"observed_at"`
	Receivers  []LaneReceiver `json:"receivers"`
}

type LaneReceiver struct {
	Name      string        `json:"name"`
	Platform  string        `json:"platform"`
	Endpoints []string      `json:"endpoints"`
	Replicas  []LaneReplica `json:"replicas"`
}

type LaneReplica struct {
	ID          string `json:"id"`
	Copies      bool   `json:"copies"`
	Terminating bool   `json:"terminating"`
}

func (c CILaneControl) Canonical() ([]byte, error) {
	c.Kind = GithubLaneControlKind
	return json.Marshal(c)
}

func (c CILaneControl) Digest() (string, error) {
	canonical, err := c.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func (c CILaneControl) MessageID() string {
	return "lane-control:" + strconv.FormatInt(c.Generation, 10) + ":" + c.ID
}

var ErrLaneControl = errors.New("lane control refused")

func (c CILaneControl) Validate() error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrLaneControl, fmt.Sprintf(format, args...))
	}
	switch {
	case c.Kind != "" && c.Kind != GithubLaneControlKind:
		return refuse("kind %q is not %s", c.Kind, GithubLaneControlKind)
	case c.Generation < 1:
		return refuse("generation %d is not positive", c.Generation)
	case c.ID == "":
		return refuse("no id")
	}
	switch c.Op {
	case LaneSuspend:
		if c.Evidence != nil {
			return refuse("a suspension carries no evidence")
		}
		return nil
	case LaneActivate:
	default:
		return refuse("op %q is neither %s nor %s", c.Op, LaneActivate, LaneSuspend)
	}
	if c.Evidence == nil || len(c.Evidence.Receivers) == 0 {
		return refuse("an activation names no receiver")
	}
	if c.Evidence.ObservedAt.IsZero() {
		return refuse("the evidence names no time it was observed")
	}
	for _, r := range c.Evidence.Receivers {
		if r.Name == "" || r.Platform == "" {
			return refuse("a receiver has no name or no platform")
		}
		if len(r.Replicas) == 0 || len(r.Endpoints) == 0 {
			return refuse("receiver %s names no replica or no endpoint", r.Name)
		}
		ids := make([]string, 0, len(r.Replicas))
		for _, replica := range r.Replicas {
			switch {
			case replica.ID == "" || slices.Contains(ids, replica.ID):
				return refuse("receiver %s has a replica with no id or a repeated id %q", r.Name, replica.ID)
			case !replica.Copies:
				return refuse("receiver %s replica %s does not copy CI deliveries", r.Name, replica.ID)
			case replica.Terminating:
				return refuse("receiver %s replica %s is terminating", r.Name, replica.ID)
			}
			ids = append(ids, replica.ID)
		}
		for _, endpoint := range r.Endpoints {
			if !slices.Contains(ids, endpoint) {
				return refuse("receiver %s routes to %s, which is none of its replicas", r.Name, endpoint)
			}
		}
	}
	return nil
}

func DecodeCILaneControl(payload []byte) (CILaneControl, error) {
	var c CILaneControl
	if err := json.Unmarshal(payload, &c); err != nil {
		return CILaneControl{}, fmt.Errorf("%w: decode: %w", ErrLaneControl, err)
	}
	if c.Kind != GithubLaneControlKind {
		return CILaneControl{}, fmt.Errorf("%w: kind %q is not %s", ErrLaneControl, c.Kind, GithubLaneControlKind)
	}
	return c, c.Validate()
}

func GithubLaneControlEnvelope(c CILaneControl) (Envelope, error) {
	canonical, err := c.Canonical()
	if err != nil {
		return Envelope{}, err
	}
	id := c.MessageID()
	return Envelope{
		Source:         CILaneControlSource,
		SourceEventID:  id,
		Topic:          CILaneControlSubject(),
		DedupeKey:      id,
		IssuedAt:       NowMillis(),
		PayloadSummary: OneLineSummary(fmt.Sprintf("ci lane %s, generation %d (%s)", c.Op, c.Generation, c.ID)),
		Payload:        string(canonical),
	}, nil
}
