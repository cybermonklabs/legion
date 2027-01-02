package aws

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

var (
	inputType            = reflect.TypeFor[pulumi.Input]()
	stringInputType      = reflect.TypeFor[pulumi.StringInput]()
	stringPtrInputType   = reflect.TypeFor[pulumi.StringPtrInput]()
	stringArrayInputType = reflect.TypeFor[pulumi.StringArrayInput]()
)

var natsSeedSecretArnShape = regexp.MustCompile(`^arn:aws(?:-[a-z0-9-]+)?:secretsmanager:[a-z0-9-]+:[0-9]{12}:secret:[A-Za-z0-9/_+=.@-]+-[A-Za-z0-9]{6}$`)

func refuseSeededName(typ, name string) error {
	if bus.HoldsSeed(name) {
		return fmt.Errorf("%s: %w", typ, core.SeedRefusal("the component's name"))
	}
	return nil
}

func seededPlainInput(args any) error {
	if path, ok := seedPath("", reflect.ValueOf(args)); ok {
		return core.SeedRefusal(path)
	}
	return nil
}

func seedPath(path string, v reflect.Value) (string, bool) {
	if v.Type().Implements(inputType) {
		return "", false
	}
	switch v.Kind() {
	case reflect.String:
		return path, bus.HoldsSeed(v.String())
	case reflect.Bool, reflect.Int, reflect.Float64:
		return "", false
	case reflect.Pointer:
		if v.IsNil() {
			return "", false
		}
		return seedPath(path, v.Elem())
	case reflect.Slice:
		for i := range v.Len() {
			if at, ok := seedPath(fmt.Sprintf("%s[%d]", path, i), v.Index(i)); ok {
				return at, true
			}
		}
		return "", false
	case reflect.Map:
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		for _, key := range keys {
			if bus.HoldsSeed(key.String()) {
				return "a key of " + path, true
			}
			if at, ok := seedPath(fmt.Sprintf("%s[%s]", path, key.String()), v.MapIndex(key)); ok {
				return at, true
			}
		}
		return "", false
	case reflect.Struct:
		for i := range v.NumField() {
			name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("pulumi"), ",")
			if path != "" {
				name = path + "." + name
			}
			if at, ok := seedPath(name, v.Field(i)); ok {
				return at, true
			}
		}
		return "", false
	}
	panic(fmt.Sprintf("seedPath: an input of kind %s at %s, which no rule covers", v.Kind(), path))
}

func refuseSeedInputs(args any, component string) {
	refuseSeedFields(reflect.ValueOf(args).Elem(), "", component)
}

func refuseSeedFields(v reflect.Value, path, component string) {
	for i := range v.NumField() {
		name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("pulumi"), ",")
		if path != "" {
			name = path + "." + name
		}
		refuseSeedField(v.Field(i), name, component)
	}
}

func refuseSeedField(f reflect.Value, input, component string) {
	refused := func(path string) error { return fmt.Errorf("%s: %w", component, core.SeedRefusal(path)) }
	switch {
	case f.Type() == stringInputType:
		if !f.IsNil() {
			f.Set(reflect.ValueOf(refuseSeedString(f.Interface().(pulumi.StringInput), func() error { return refused(input) })))
		}
	case f.Type() == stringPtrInputType:
		if !f.IsNil() {
			f.Set(reflect.ValueOf(f.Interface().(pulumi.StringPtrInput).ToStringPtrOutput().ApplyT(func(s *string) (*string, error) {
				if s != nil && bus.HoldsSeed(*s) {
					return nil, refused(input)
				}
				return s, nil
			}).(pulumi.StringPtrOutput)))
		}
	case f.Type() == stringArrayInputType:
		if !f.IsNil() {
			f.Set(reflect.ValueOf(f.Interface().(pulumi.StringArrayInput).ToStringArrayOutput().ApplyT(func(s []string) ([]string, error) {
				for j, e := range s {
					if bus.HoldsSeed(e) {
						return nil, refused(fmt.Sprintf("%s[%d]", input, j))
					}
				}
				return s, nil
			}).(pulumi.StringArrayOutput)))
		}
	case f.Type().Implements(inputType):
		panic(fmt.Sprintf("refuseSeedInputs: input %s is a %s, which no rule covers", input, f.Type()))
	case f.Kind() == reflect.Pointer && f.Type().Elem().Kind() == reflect.Struct:
		if !f.IsNil() {
			copied := reflect.New(f.Type().Elem())
			copied.Elem().Set(f.Elem())
			refuseSeedFields(copied.Elem(), input, component)
			f.Set(copied)
		}
	case f.Kind() == reflect.Slice && (f.Type().Elem().Kind() == reflect.Struct || f.Type().Elem().Implements(inputType)):
		copied := reflect.MakeSlice(f.Type(), f.Len(), f.Len())
		reflect.Copy(copied, f)
		for j := range copied.Len() {
			refuseSeedField(copied.Index(j), fmt.Sprintf("%s[%d]", input, j), component)
		}
		if !f.IsNil() {
			f.Set(copied)
		}
	case f.Kind() == reflect.Map && f.Type().Elem() == stringInputType:
		copied := reflect.MakeMapWithSize(f.Type(), f.Len())
		for entry := f.MapRange(); entry.Next(); {
			value := reflect.New(stringInputType).Elem()
			value.Set(entry.Value())
			refuseSeedField(value, fmt.Sprintf("%s[%s]", input, entry.Key()), component)
			copied.SetMapIndex(entry.Key(), value)
		}
		f.Set(copied)
	case f.Kind() == reflect.Struct:
		refuseSeedFields(f, input, component)
	case plainSeedKind(f.Type()):
	default:
		panic(fmt.Sprintf("refuseSeedInputs: input %s is a %s, which no rule covers", input, f.Type()))
	}
}

func plainSeedKind(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Float64:
		return true
	case reflect.Pointer, reflect.Slice:
		return plainSeedKind(t.Elem())
	case reflect.Map:
		return t.Key().Kind() == reflect.String && plainSeedKind(t.Elem())
	}
	return false
}

func refuseSeedString(in pulumi.StringInput, refused func() error) pulumi.StringOutput {
	return in.ToStringOutput().ApplyT(func(s string) (string, error) {
		if bus.HoldsSeed(s) {
			return "", refused()
		}
		return s, nil
	}).(pulumi.StringOutput)
}
