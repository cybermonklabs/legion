package core

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type PyJSONOptions struct {
	SortKeys    bool
	EnsureASCII bool
}

type Field struct {
	Key   string
	Value any
}

type Object []Field

func PyJSON(v any, opts PyJSONOptions) string {
	var b strings.Builder
	writePyJSON(&b, reflect.ValueOf(v), opts)
	return b.String()
}

func writePyJSON(b *strings.Builder, v reflect.Value, opts PyJSONOptions) {
	if !v.IsValid() {
		b.WriteString("null")
		return
	}
	if v.Type() == objectType {
		writePyObject(b, v.Interface().(Object), opts)
		return
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			b.WriteString("null")
			return
		}
		writePyJSON(b, v.Elem(), opts)
	case reflect.Bool:
		b.WriteString(strconv.FormatBool(v.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		b.WriteString(strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		b.WriteString(strconv.FormatUint(v.Uint(), 10))
	case reflect.String:
		writePyString(b, v.String(), opts.EnsureASCII)
	case reflect.Slice, reflect.Array:
		b.WriteByte('[')
		for i := range v.Len() {
			if i > 0 {
				b.WriteString(", ")
			}
			writePyJSON(b, v.Index(i), opts)
		}
		b.WriteByte(']')
	case reflect.Map:
		panic(fmt.Sprintf("core.PyJSON: %s has no key order; build a core.Object, a dict in a known order", v.Type()))
	case reflect.Float32, reflect.Float64:
		panic(fmt.Sprintf("core.PyJSON: %s is not supported: Python's float repr is not Go's", v.Type()))
	default:
		panic(fmt.Sprintf("core.PyJSON: %s is not a JSON value", v.Type()))
	}
}

var objectType = reflect.TypeFor[Object]()

func writePyObject(b *strings.Builder, o Object, opts PyJSONOptions) {
	seen := make(map[string]bool, len(o))
	for _, field := range o {
		if seen[field.Key] {
			panic(fmt.Sprintf("core.PyJSON: an Object holds the key %q twice; a dict holds each key once", field.Key))
		}
		seen[field.Key] = true
	}
	if opts.SortKeys {
		o = slices.Clone(o)
		slices.SortFunc(o, func(x, y Field) int { return strings.Compare(x.Key, y.Key) })
	}
	b.WriteByte('{')
	for i, field := range o {
		if i > 0 {
			b.WriteString(", ")
		}
		writePyString(b, field.Key, opts.EnsureASCII)
		b.WriteString(": ")
		writePyJSON(b, reflect.ValueOf(field.Value), opts)
	}
	b.WriteByte('}')
}

var pyEscapes = map[rune]string{'"': `\"`, '\\': `\\`, '\b': `\b`, '\f': `\f`, '\n': `\n`, '\r': `\r`, '\t': `\t`}

func writePyString(b *strings.Builder, s string, ensureASCII bool) {
	if !utf8.ValidString(s) {
		panic(fmt.Sprintf("core.PyJSON: %q is not valid UTF-8", s))
	}
	b.WriteByte('"')
	for _, r := range s {
		if escape, ok := pyEscapes[r]; ok {
			b.WriteString(escape)
			continue
		}
		switch {
		case r < 0x20:
			fmt.Fprintf(b, `\u%04x`, r)
		case !ensureASCII || r <= 0x7e:
			b.WriteRune(r)
		case r < 0x10000:
			fmt.Fprintf(b, `\u%04x`, r)
		default:
			n := r - 0x10000
			fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800|(n>>10)&0x3ff, 0xdc00|n&0x3ff)
		}
	}
	b.WriteByte('"')
}

func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, unsafeInShell) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func unsafeInShell(r rune) bool {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		return false
	}
	return !strings.ContainsRune("_@%+=:,./-", r)
}

func ShellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = ShellQuote(arg)
	}
	return strings.Join(quoted, " ")
}
