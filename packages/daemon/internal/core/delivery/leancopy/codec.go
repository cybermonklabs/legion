// Package leancopy carries the delivery core's values to its Lean copy, the module
// Cores.Delivery.Link of internal/core/lean, and back, in the encoding of internal/core/leancodec.
// Only tests import it.
//
// The encoding walks each value by reflection, so every field that the Go declares is on the wire in
// declaration order: a field that the copy lacks, or holds in another place, fails the round trip of
// its type instead of passing unseen.
package leancopy

import (
	"fmt"
	"reflect"

	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
)

// Put writes v: an int64 kind, a bool, a string kind, a slice of these or a struct of them.
func Put(w *leancodec.Writer, v any) {
	put(w, reflect.ValueOf(v))
}

func put(w *leancodec.Writer, v reflect.Value) {
	switch v.Kind() {
	case reflect.Int64:
		w.Int64(v.Int())
	case reflect.Bool:
		w.Bool(v.Bool())
	case reflect.String:
		w.String(v.String())
	case reflect.Slice:
		w.Len(v.Len())
		for i := range v.Len() {
			put(w, v.Index(i))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			put(w, v.Field(i))
		}
	default:
		panic(fmt.Sprintf("leancopy: the encoding has no %s", v.Type()))
	}
}

// Get reads a value of type T. A list of count 0 reads as nil, as leancodec.ReadList reads it.
func Get[T any](r *leancodec.Reader) T {
	var v T
	get(r, reflect.ValueOf(&v).Elem())
	return v
}

// GetAs reads a value of the type of like.
func GetAs(r *leancodec.Reader, like any) any {
	v := reflect.New(reflect.TypeOf(like)).Elem()
	get(r, v)
	return v.Interface()
}

func get(r *leancodec.Reader, v reflect.Value) {
	switch v.Kind() {
	case reflect.Int64:
		v.SetInt(r.Int64())
	case reflect.Bool:
		v.SetBool(r.Bool())
	case reflect.String:
		v.SetString(r.String())
	case reflect.Slice:
		n := r.Len()
		if n == 0 || r.Err() != nil {
			return
		}
		s := reflect.MakeSlice(v.Type(), n, n)
		for i := range n {
			get(r, s.Index(i))
			if r.Err() != nil {
				return
			}
		}
		v.Set(s)
	case reflect.Struct:
		for i := range v.NumField() {
			get(r, v.Field(i))
		}
	default:
		panic(fmt.Sprintf("leancopy: the encoding has no %s", v.Type()))
	}
}

// Encode is v's whole encoding.
func Encode(v any) []byte {
	var w leancodec.Writer
	Put(&w, v)
	return w.Bytes()
}

// Decode reads exactly one value of type T from b.
func Decode[T any](b []byte) (T, error) {
	r := leancodec.NewReader(b)
	v := Get[T](r)
	return v, r.Done()
}

// Mark is Cores/Codec.lean's Mark of v at place: a struct at place p marks its field j (the first
// is 1) at p+j, and a list at place p its element k (the first is 0) at p+k.
func Mark(place int64, v any) any {
	return mark(place, reflect.ValueOf(v)).Interface()
}

func mark(place int64, v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	switch v.Kind() {
	case reflect.Int64:
		out.SetInt(leancodec.MarkInt64(place, v.Int()))
	case reflect.Bool:
		out.SetBool(leancodec.MarkBool(place, v.Bool()))
	case reflect.String:
		out.SetString(leancodec.MarkString(place, v.String()))
	case reflect.Slice:
		if v.Len() == 0 {
			return out
		}
		s := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for k := range v.Len() {
			s.Index(k).Set(mark(place+int64(k), v.Index(k)))
		}
		out.Set(s)
	case reflect.Struct:
		for j := range v.NumField() {
			out.Field(j).Set(mark(place+int64(j)+1, v.Field(j)))
		}
	default:
		panic(fmt.Sprintf("leancopy: Mark has no %s", v.Type()))
	}
	return out
}
