package pg

import (
	"context"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

func registerStorableCodecs(_ context.Context, conn *pgx.Conn) error {
	types := conn.TypeMap()
	for _, name := range []string{"text", "varchar", "bpchar", "name"} {
		if err := wrapCodec(types, name, storetext.TextBytes, false); err != nil {
			return err
		}
	}
	if err := wrapCodec(types, "json", storetext.JSON, false); err != nil {
		return err
	}
	return wrapCodec(types, "jsonb", storetext.JSON, true)
}

func wrapCodec(types *pgtype.Map, name string, rule func([]byte) []byte, versioned bool) error {
	inner, ok := types.TypeForName(name)
	if !ok {
		return fmt.Errorf("the connection's type map has no %s type to wrap in the store's text rule", name)
	}
	types.RegisterType(&pgtype.Type{
		Name:  inner.Name,
		OID:   inner.OID,
		Codec: &storableCodec{Codec: inner.Codec, rule: rule, versioned: versioned},
	})
	return nil
}

type storableCodec struct {
	pgtype.Codec
	rule      func([]byte) []byte
	versioned bool
}

func (c *storableCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	skip := 0
	if c.versioned && format == pgtype.BinaryFormatCode {
		skip = 1
	}
	if plan := c.Codec.PlanEncode(m, oid, format, value); plan != nil {
		return &storablePlan{next: plan, rule: c.rule, skip: skip}
	}
	unwrap, plain, ok := plainString(value)
	if !ok {
		return nil
	}
	plan := c.Codec.PlanEncode(m, oid, format, plain)
	if plan == nil {
		return nil
	}
	unwrap.SetNext(plan)
	return &storablePlan{next: unwrap, rule: c.rule, skip: skip}
}

func plainString(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if _, ok := value.(*string); ok {
		return pgtype.TryWrapDerefPointerEncodePlan(value)
	}
	if value != nil && reflect.TypeOf(value).Kind() == reflect.String {
		return pgtype.TryWrapFindUnderlyingTypeEncodePlan(value)
	}
	return nil, nil, false
}

type storablePlan struct {
	next pgtype.EncodePlan
	rule func([]byte) []byte
	skip int
}

func (p *storablePlan) Encode(value any, buf []byte) ([]byte, error) {
	start := len(buf) + p.skip
	out, err := p.next.Encode(value, buf)
	if err != nil || out == nil || len(out) < start {
		return out, err
	}
	encoded := out[start:]
	storable := p.rule(encoded)
	if len(storable) == len(encoded) && (len(encoded) == 0 || &storable[0] == &encoded[0]) {
		return out, nil
	}
	return append(out[:start], storable...), nil
}
