//go:build testhooks

package bus

// KeyValueWrap is a test's stand-in between a store and its bucket.
type KeyValueWrap struct {
	wrap func(KeyValue) KeyValue
}

func KeyValueWrapForTest(wrap func(KeyValue) KeyValue) KeyValueWrap { return KeyValueWrap{wrap: wrap} }

func (w KeyValueWrap) Apply(kv KeyValue) KeyValue {
	if w.wrap == nil {
		return kv
	}
	return w.wrap(kv)
}
