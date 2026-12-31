package envoytools_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/envoytools"
)

func choicesOf(t *testing.T, declined ...string) envoytools.Choices {
	t.Helper()
	var choices envoytools.Choices
	value := reflect.ValueOf(&choices).Elem()
	for _, name := range declined {
		field := value.FieldByName("Decline" + name)
		if !field.IsValid() || field.Kind() != reflect.Bool {
			t.Fatalf("Choices has no switch Decline%s", name)
		}
		field.SetBool(true)
	}
	return choices
}

func TestChoicesHoldEachSwitchOfTheSpecAndNoOther(t *testing.T) {
	var want struct {
		Source   string `json:"source"`
		Switches []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"switches"`
	}
	readFixture(t, "switches.json", &want)
	var names []string
	for _, s := range want.Switches {
		if s.Source == "" {
			t.Errorf("switch %s names no source", s.Name)
		}
		names = append(names, "Decline"+s.Name)
	}
	if len(names) == 0 {
		t.Fatal("the fixture names no switch, so nothing was compared: UNKNOWN")
	}
	typ := reflect.TypeFor[envoytools.Choices]()
	var got []string
	for i := range typ.NumField() {
		field := typ.Field(i)
		if field.Type.Kind() != reflect.Bool {
			t.Errorf("Choices.%s is a %s; want a bool switch whose zero value is the change", field.Name, field.Type)
		}
		got = append(got, field.Name)
	}
	slices.Sort(got)
	slices.Sort(names)
	if !slices.Equal(got, names) {
		t.Errorf("Choices fields\n%v\nwant the switches of the spec\n%v", got, names)
	}
}
