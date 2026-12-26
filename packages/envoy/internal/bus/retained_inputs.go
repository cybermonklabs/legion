package bus

import (
	"maps"
	"slices"

	"github.com/nats-io/nats.go"
)

func copiedValue[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func copiedPlacement(value *nats.Placement) *nats.Placement {
	copy := copiedValue(value)
	if copy != nil {
		copy.Tags = slices.Clone(value.Tags)
	}
	return copy
}

func copiedSource(value *nats.StreamSource) *nats.StreamSource {
	copy := copiedValue(value)
	if copy != nil {
		copy.OptStartTime = copiedValue(value.OptStartTime)
		copy.SubjectTransforms = slices.Clone(value.SubjectTransforms)
		copy.External = copiedValue(value.External)
	}
	return copy
}

func copiedSources(values []*nats.StreamSource) []*nats.StreamSource {
	copies := slices.Clone(values)
	for i, value := range values {
		copies[i] = copiedSource(value)
	}
	return copies
}

func copiedKeyValueConfig(value *nats.KeyValueConfig) *nats.KeyValueConfig {
	copy := copiedValue(value)
	if copy != nil {
		copy.Placement = copiedPlacement(value.Placement)
		copy.RePublish = copiedValue(value.RePublish)
		copy.Mirror = copiedSource(value.Mirror)
		copy.Sources = copiedSources(value.Sources)
	}
	return copy
}

func copiedStreamConfig(value *nats.StreamConfig) *nats.StreamConfig {
	copy := copiedValue(value)
	if copy != nil {
		copy.Subjects = slices.Clone(value.Subjects)
		copy.Placement = copiedPlacement(value.Placement)
		copy.Mirror = copiedSource(value.Mirror)
		copy.Sources = copiedSources(value.Sources)
		copy.SubjectTransform = copiedValue(value.SubjectTransform)
		copy.RePublish = copiedValue(value.RePublish)
		copy.Metadata = maps.Clone(value.Metadata)
	}
	return copy
}

func copiedConsumerConfig(value *nats.ConsumerConfig) *nats.ConsumerConfig {
	copy := copiedValue(value)
	if copy != nil {
		copy.OptStartTime = copiedValue(value.OptStartTime)
		copy.BackOff = slices.Clone(value.BackOff)
		copy.FilterSubjects = slices.Clone(value.FilterSubjects)
		copy.Metadata = maps.Clone(value.Metadata)
	}
	return copy
}

func copiedMessage(value *nats.Msg) *nats.Msg {
	copy := copiedValue(value)
	if copy != nil {
		copy.Data = slices.Clone(value.Data)
		if value.Header != nil {
			copy.Header = make(nats.Header, len(value.Header))
			for key, values := range value.Header {
				copy.Header[key] = slices.Clone(values)
			}
		}
	}
	return copy
}

func copiedOptions[O any](opts []O) []O {
	copy := slices.Clone(opts)
	for i, opt := range opts {
		var value any
		switch opt := any(opt).(type) {
		case *nats.ContextOpt:
			if opt != nil {
				value = *opt
			}
		case *nats.MaxWait:
			if opt != nil {
				value = *opt
			}
		case *nats.AckWait:
			if opt != nil {
				value = *opt
			}
		case *nats.StreamInfoRequest:
			value = copiedValue(opt)
		}
		if value != nil {
			copy[i] = value.(O)
		}
	}
	return copy
}
