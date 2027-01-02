package loginwire_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/loginwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

func travel[W any](t *testing.T, sent W) W {
	t.Helper()
	wire, err := json.Marshal(sent)
	require.NoError(t, err)
	var got W
	require.NoError(t, json.Unmarshal(wire, &got), "%s", wire)
	return got
}

func fill(t *testing.T, field reflect.Value) {
	t.Helper()
	switch field.Kind() {
	case reflect.String:
		field.SetString("example")
	case reflect.Bool:
		field.SetBool(true)
	case reflect.Int64:
		field.SetInt(7)
	case reflect.Pointer:
		field.Set(reflect.New(field.Type().Elem()))
		fill(t, field.Elem())
	case reflect.Slice:
		field.Set(reflect.MakeSlice(field.Type(), 2, 2))
		fill(t, field.Index(0))
	case reflect.Struct:
		for i := range field.NumField() {
			fill(t, field.Field(i))
		}
	default:
		t.Fatalf("no value for a %s", field.Type())
	}
}

func requireTravels[V any](t *testing.T, travels func(V) V) {
	t.Helper()
	fields := reflect.TypeFor[V]()
	for i := range fields.NumField() {
		var sent V
		field := reflect.ValueOf(&sent).Elem().Field(i)
		fill(t, field)
		require.Equal(t, sent, travels(sent), "%s with its %s alone", fields, fields.Field(i).Name)
		switch field.Kind() {
		case reflect.Slice:
			field.Set(reflect.MakeSlice(field.Type(), 0, 0))
		case reflect.Pointer:
			field.Set(reflect.New(field.Type().Elem()))
		default:
			continue
		}
		require.Equal(t, sent, travels(sent), "%s with an empty %s", fields, fields.Field(i).Name)
	}
	var nothing V
	require.Equal(t, nothing, travels(nothing), "%s with nothing in it", fields)
}

func TestEachFieldTravels(t *testing.T) {
	t.Parallel()
	requireTravels(t, func(r sessionpath.TokenRequest) sessionpath.TokenRequest {
		return sessionpath.TokenRequest(travel(t, loginwire.TokenRequest(r)))
	})
	requireTravels(t, func(told sessionpath.Told) sessionpath.Told { return sessionpath.Told(travel(t, loginwire.Told(told))) })
	requireTravels(t, func(s sessionpath.Standing) sessionpath.Standing {
		return sessionpath.Standing(travel(t, loginwire.Standing(s)))
	})
	for _, serves := range []bool{false, true} {
		requireTravels(t, func(l sessionpath.Login) sessionpath.Login {
			got := travel(t, loginwire.LoginOf(l, serves))
			require.Equal(t, serves, got.Serves)
			return got.Login()
		})
	}
	requireTravels(t, func(l sessionlist.List) sessionlist.List {
		got := travel(t, loginwire.ListOf("example-session", l))
		require.Equal(t, "example-session", got.Session)
		return got.List()
	})
	for _, parts := range [][]string{nil, {}, {sessionlist.DiffersInProjects, sessionlist.DiffersInAccess}} {
		require.Equal(t, parts, travel(t, loginwire.Parts{Differs: parts}).Differs)
	}
}
