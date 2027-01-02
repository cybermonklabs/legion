package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

type shape struct {
	kind    string
	value   string
	element *shape
	choices []shape
	fields  []field
	open    bool
}

type field struct {
	name     string
	typeOf   shape
	optional bool
}

func atom(kind string) shape { return shape{kind: kind} }

func ref(name string) shape { return shape{kind: "reference", value: name} }

func literal(value any) shape { return shape{kind: "literal", value: jsonText(value)} }

func array(item shape) shape { return shape{kind: "array", element: &item} }

func union(choices ...shape) shape { return shape{kind: "union", choices: choices} }

func object(fields ...field) shape { return shape{kind: "object", fields: fields} }

func required(name string, value shape) field { return field{name: name, typeOf: value} }

func optional(name string, value shape) field {
	return field{name: name, typeOf: value, optional: true}
}

func jsonText(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func (s shape) typescript() string {
	switch s.kind {
	case "reference", "literal":
		return s.value
	case "integer", "generation":
		return "number"
	case "array":
		return "ReadonlyArray<" + s.element.typescript() + ">"
	case "union":
		values := make([]string, 0, len(s.choices))
		for _, v := range s.choices {
			text := v.typescript()
			if !slices.Contains(values, text) {
				values = append(values, text)
			}
		}
		return strings.Join(values, " | ")
	case "object":
		var fields []string
		for _, f := range s.fields {
			marker := ""
			if f.optional {
				marker = "?"
			}
			fields = append(fields, "readonly "+jsonText(f.name)+marker+": "+f.typeOf.typescript())
		}
		if s.open {
			fields = append(fields, "readonly [field: string]: unknown")
		}
		return "{ " + strings.Join(fields, "; ") + " }"
	default:
		return s.kind
	}
}

func (s shape) check(value string) string {
	switch s.kind {
	case "reference":
		return "is" + s.value + "(" + value + ")"
	case "literal":
		return value + " === " + s.value
	case "unknown":
		return "true"
	case "undefined", "null":
		return value + " === " + s.kind
	case "integer":
		return "Number.isSafeInteger(" + value + ")"
	case "generation":
		return "(typeof " + value + " === \"number\" && " + value + " > 0 && " + value + " <= ENGINE_MAX_GENERATION && Number.isSafeInteger(" + value + "))"
	case "number":
		return "Number.isFinite(" + value + ")"
	case "array":
		return "(Array.isArray(" + value + ") && " + value + ".every((item: unknown) => " + s.element.check("item") + "))"
	case "union":
		choices := make([]string, 0, len(s.choices))
		for _, choice := range s.choices {
			choices = append(choices, choice.check(value))
		}
		return "(" + strings.Join(choices, " || ") + ")"
	case "object":
		checks := []string{"isObject(" + value + ")"}
		for _, f := range s.fields {
			key := jsonText(f.name)
			has := "Object.hasOwn(" + value + ", " + key + ")"
			valid := f.typeOf.check(value + "[" + key + "]")
			if f.optional {
				checks = append(checks, "(!"+has+" || "+valid+")")
			} else {
				checks = append(checks, has, valid)
			}
		}
		return "(" + strings.Join(checks, " && ") + ")"
	default:
		return "typeof " + value + " === " + jsonText(s.kind)
	}
}

type module struct {
	prefix    string
	constants map[string]any
	bindings  map[reflect.Type]shape
	types     map[string]shape
}

func newModule(prefix string, constants map[string]any) *module {
	return &module{prefix: prefix, constants: constants, bindings: make(map[reflect.Type]shape), types: make(map[string]shape)}
}

func define[T any](m *module, name string, body shape) {
	m.bindings[reflect.TypeFor[T]()] = ref(name)
	m.types[name] = body
}

func (m *module) typeOf(t reflect.Type) shape {
	if value, ok := m.bindings[t]; ok {
		return value
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return atom("unknown")
	}
	switch t.Kind() {
	case reflect.Pointer:
		return m.typeOf(t.Elem())
	case reflect.String:
		return atom("string")
	case reflect.Bool:
		return atom("boolean")
	case reflect.Int, reflect.Int64, reflect.Uint64:
		return atom("integer")
	case reflect.Float32, reflect.Float64:
		return atom("number")
	case reflect.Slice:
		return array(m.typeOf(t.Elem()))
	case reflect.Struct:
		name := m.prefix + t.Name()
		m.bindings[t] = ref(name)
		m.types[name] = object(m.fields(t)...)
		return ref(name)
	default:
		panic(fmt.Sprintf("no TypeScript representation for Go type %s", t))
	}
}

func (m *module) fields(t reflect.Type) []field {
	var out []field
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		name, options, tagged := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if f.Anonymous && name == "" && !tagged {
			out = append(out, m.fields(f.Type)...)
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, field{
			name: name, typeOf: m.typeOf(f.Type),
			optional: slices.Contains(strings.Split(options, ","), "omitempty") || slices.Contains(strings.Split(options, ","), "omitzero"),
		})
	}
	return out
}

func (m *module) variants(t reflect.Type, discriminator string, values ...any) shape {
	var variants []shape
	for _, value := range values {
		name := fmt.Sprint(value)
		fields := []field{required(discriminator, literal(value))}
		for f := range t.Fields() {
			key, options, _ := strings.Cut(f.Tag.Get("json"), ",")
			if key == discriminator {
				continue
			}
			restrictions := f.Tag.Get("variant")
			valueType := m.typeOf(f.Type)
			if restrictions == "" {
				fields = append(fields, field{key, valueType, options != ""})
				continue
			}
			for variant := range strings.SplitSeq(restrictions, ",") {
				kind, markedOptional := strings.CutSuffix(variant, "?")
				if kind == name {
					fields = append(fields, field{key, valueType, markedOptional})
				}
			}
		}
		variants = append(variants, object(fields...))
	}
	return union(variants...)
}

func (m *module) render(appendExports func(*bytes.Buffer)) []byte {
	var out bytes.Buffer
	fmt.Fprintln(&out, "// Code generated by agenthost/abi/protocolgen. DO NOT EDIT.")
	for _, name := range slices.Sorted(maps.Keys(m.constants)) {
		fmt.Fprintf(&out, "export const %s = %s as const\n", name, jsonText(m.constants[name]))
	}
	fmt.Fprintln(&out)
	fmt.Fprintln(&out, "function isObject(value: unknown): value is Record<string, unknown> {")
	fmt.Fprintln(&out, "  return typeof value === \"object\" && value !== null && !Array.isArray(value)")
	fmt.Fprintln(&out, "}")
	for _, name := range slices.Sorted(maps.Keys(m.types)) {
		s := m.types[name]
		fmt.Fprintf(&out, "\nexport type %s = %s\n", name, s.typescript())
		fmt.Fprintf(&out, "function is%s(value: unknown): value is %s {\n  return %s\n}\n", name, name, s.check("value"))
		fmt.Fprintf(&out, "export function decode%s(value: unknown): %s | undefined {\n  return is%s(value) ? value : undefined\n}\n", name, name, name)
	}
	appendExports(&out)
	return out.Bytes()
}
