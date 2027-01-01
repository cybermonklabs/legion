package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
)

const controllerDeliveryAtomicMetadata = "dispatch.controller-delivery-atomic"

func controllerDeliveryEnabled(lookup func(string) (string, bool)) bool {
	value, _ := lookup(ControllerDeliveryGateEnvVar)
	return value == "on"
}

func (c *Client) ensureControllerDeliveryStream(ctx context.Context, conn *nats.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, c.jetStreamWait())
	defer cancel()
	read := func() (map[string]json.RawMessage, bool, error) {
		var config map[string]json.RawMessage
		response, err := controllerDeliveryStreamCall(ctx, conn, "STREAM.INFO", nil)
		if err != nil {
			return nil, false, err
		}
		if err := json.Unmarshal(response.Config, &config); err != nil {
			return nil, false, err
		}
		return config, string(config["allow_atomic"]) == "true", nil
	}
	config, enabled, err := read()
	if err != nil {
		return err
	}
	if c.operatorMade {
		if !enabled {
			return fmt.Errorf("%s requires allow_atomic on operator-made %s", ControllerDeliveryGateEnvVar, Stream)
		}
		return nil
	}
	var metadata map[string]string
	if encoded := config["metadata"]; encoded != nil {
		if err := json.Unmarshal(encoded, &metadata); err != nil {
			return err
		}
	}
	if enabled && metadata[controllerDeliveryAtomicMetadata] == "1" {
		return nil
	}
	if MetadataGeneration(metadata, streamGenerationKey) > streamConfigGeneration {
		return fmt.Errorf("a newer deployment must enable allow_atomic on %s", Stream)
	}
	metadata = stampGeneration(OwnMetadata(metadata, 1))
	metadata[controllerDeliveryAtomicMetadata] = "1"
	config["metadata"], err = json.Marshal(metadata)
	if err != nil {
		return err
	}
	config["allow_atomic"] = json.RawMessage("true")
	body, err := json.Marshal(config)
	if err != nil {
		return err
	}
	if _, err := controllerDeliveryStreamCall(ctx, conn, "STREAM.UPDATE", body); err != nil {
		return err
	}
	_, enabled, err = read()
	if err != nil {
		return err
	}
	if !enabled {
		return fmt.Errorf("%s did not report allow_atomic after its update", Stream)
	}
	return nil
}

func updateAtomicNotificationStream(conn *nats.Conn, ctx context.Context, cfg *nats.StreamConfig) (*nats.StreamInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, PublishBound)
	defer cancel()
	body, err := json.Marshal(struct {
		*nats.StreamConfig
		AllowAtomic bool `json:"allow_atomic"`
	}{cfg, true})
	if err != nil {
		return nil, err
	}
	response, err := controllerDeliveryStreamCall(ctx, conn, "STREAM.UPDATE", body)
	if err != nil {
		return nil, err
	}
	if response.StreamInfo == nil {
		response.StreamInfo = &nats.StreamInfo{}
	}
	if err := json.Unmarshal(response.Config, &response.StreamInfo.Config); err != nil {
		return nil, err
	}
	return response.StreamInfo, nil
}

type controllerDeliveryStreamResponse struct {
	*nats.StreamInfo
	Config json.RawMessage `json:"config"`
	Error  *nats.APIError  `json:"error"`
}

func controllerDeliveryStreamCall(ctx context.Context, conn *nats.Conn, operation string, body []byte) (controllerDeliveryStreamResponse, error) {
	msg, err := conn.RequestWithContext(ctx, jsAPI(operation, Stream), body)
	if err != nil {
		return controllerDeliveryStreamResponse{}, err
	}
	var response controllerDeliveryStreamResponse
	if err := json.Unmarshal(msg.Data, &response); err != nil {
		return controllerDeliveryStreamResponse{}, err
	}
	if response.Error != nil {
		return controllerDeliveryStreamResponse{}, response.Error
	}
	if len(response.Config) == 0 {
		return controllerDeliveryStreamResponse{}, errors.New("notification stream reply did not include its configuration")
	}
	return response, nil
}
