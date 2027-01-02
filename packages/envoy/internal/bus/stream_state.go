package bus

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/eventline"
)

type sessionStreamState struct {
	id      string
	lastSeq uint64
}

func (s sessionStreamState) streamID() (string, error) {
	if s.id == "" {
		return "", ErrNoStreamID
	}
	return s.id, nil
}

func (c *Client) readStreamState(ctx context.Context) (sessionStreamState, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+Stream, nil)
	if err != nil {
		return sessionStreamState{}, err
	}
	state, err := decodeStreamState(reply.Data)
	eventline.APIError("Client.readStreamState", "STREAM.INFO", err)
	return state, err
}

func decodeStreamState(data []byte) (sessionStreamState, error) {
	var response struct {
		Config struct {
			Name     string            `json:"name"`
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		State struct {
			LastSeq uint64 `json:"last_seq"`
		} `json:"state"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, err)
	}
	if response.Error != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, response.Error)
	}
	if err := RefuseOtherStream(Stream, response.Config.Name); err != nil {
		return sessionStreamState{}, fmt.Errorf("bus: read the info of %s: %w", Stream, err)
	}
	return sessionStreamState{id: response.Config.Metadata[StreamIDMetadataKey], lastSeq: response.State.LastSeq}, nil
}

func (c *Client) StreamID(ctx context.Context) (string, error) {
	id, _, err := c.StreamIDAndLastSequence(ctx)
	return id, err
}

func (c *Client) StreamIDAndLastSequence(ctx context.Context) (string, uint64, error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return "", 0, err
	}
	id, err := state.streamID()
	return id, state.lastSeq, err
}
