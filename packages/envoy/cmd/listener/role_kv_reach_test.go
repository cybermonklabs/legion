package main

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"unsafe"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	natsgo "github.com/nats-io/nats.go"
)

func registryRoleKV(t *testing.T, registry *store.Registry) natsgo.KeyValue {
	t.Helper()
	mu := registryRoleKVMutex(registry)
	mu.RLock()
	defer mu.RUnlock()
	field := reflect.ValueOf(registry).Elem().FieldByName("roleKV")
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(bus.KeyValue).Legacy()
}

func setRegistryRoleKV(t *testing.T, registry *store.Registry, kv natsgo.KeyValue) {
	t.Helper()
	swapRegistryRoleHandle(t, registry, func(base bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(kv, watchHandleFor(kv, base.WatchHandle()), base.Streams())
	})
}

func swapRegistryRoleHandle(t *testing.T, registry *store.Registry, swap func(bus.KeyValue) bus.KeyValue) {
	t.Helper()
	mu := registryRoleKVMutex(registry)
	mu.Lock()
	defer mu.Unlock()
	field := reflect.ValueOf(registry).Elem().FieldByName("roleKV")
	current := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	current.Set(reflect.ValueOf(swap(current.Interface().(bus.KeyValue))))
}

func registryRoleKVMutex(registry *store.Registry) *sync.RWMutex {
	field := reflect.ValueOf(registry).Elem().FieldByName("kvMu")
	return (*sync.RWMutex)(unsafe.Pointer(field.UnsafeAddr()))
}

type bucketThatFails struct {
	natsgo.KeyValue
	before func()
	err    error
}

func (kv bucketThatFails) Get(string) (natsgo.KeyValueEntry, error) {
	if kv.before != nil {
		kv.before()
	}
	return nil, kv.err
}

func (kv bucketThatFails) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return kv.Get("")
}
