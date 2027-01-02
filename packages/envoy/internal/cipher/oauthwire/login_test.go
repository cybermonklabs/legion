package oauthwire_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestTheLoginsAnswerCarriesEveryField(t *testing.T) {
	t.Parallel()
	var answer oauthwire.Introspection
	fill(t, "Introspection", reflect.ValueOf(&answer).Elem())
	raw, err := json.Marshal(oauthwire.ForLogin(answer, "example-database"))
	if err != nil {
		t.Fatal(err)
	}
	var read oauthwire.LoginIntrospection
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("the answer %s does not read back: %v", raw, err)
	}
	if got := read.Answer(); !reflect.DeepEqual(got, answer) {
		t.Errorf("the answer %s reads back as\n%+v, want\n%+v", raw, got, answer)
	}
	if read.Login.Database != "example-database" {
		t.Errorf("the answer names the database %q, want %q", read.Login.Database, "example-database")
	}
}

func fill(t *testing.T, name string, value reflect.Value) {
	t.Helper()
	if value.Type() == reflect.TypeFor[json.RawMessage]() {
		value.SetBytes([]byte(`{"scope":"person"}`))
		return
	}
	switch value.Kind() {
	case reflect.Bool:
		value.SetBool(true)
	case reflect.String:
		value.SetString("example " + name)
	case reflect.Int64:
		value.SetInt(int64(len(name)))
	case reflect.Slice:
		value.Set(reflect.MakeSlice(value.Type(), 1, 1))
		fill(t, name, value.Index(0))
	case reflect.Pointer:
		if strings.HasSuffix(name, ".Act.Act") {
			return
		}
		value.Set(reflect.New(value.Type().Elem()))
		fill(t, name, value.Elem())
	case reflect.Struct:
		for i := range value.NumField() {
			fill(t, name+"."+value.Type().Field(i).Name, value.Field(i))
		}
	default:
		t.Fatalf("%s is a %s, which this test cannot fill", name, value.Kind())
	}
}
