//go:build !testhooks

package bus

type KeyValueWrap struct{}

func (KeyValueWrap) Apply(kv KeyValue) KeyValue { return kv }
