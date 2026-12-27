package bus_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// The operations through which catch-up and fanoutready reach a direct get, a leader read of a key,
// the sending connection's user expiry, a refusal of the budget write, their credential and the hub
// gate take and answer no type of a package under github.com/nats-io/, nor any parameter, result,
// field or callback that names one, as the bus's API form says. A *bus.Client is the handle the
// form names and is not read into. The control is Client.Connection and RequestConfirmedOnConn,
// which hand out and take nats.go's own types, and which the same reading names.
func TestTheOperationsThatReplaceCatchUpsRawHandlesNameNoNATSType(t *testing.T) {
	t.Parallel()
	for name, operation := range map[string]reflect.Type{
		"Client.DirectLastBySubject":              methodType((*bus.Client).DirectLastBySubject),
		"Client.ReadKeyFromLeader":                methodType((*bus.Client).ReadKeyFromLeader),
		"Client.UserExpiry":                       methodType((*bus.Client).UserExpiry),
		"Client.PublishIfLastSubjectSequenceSent": methodType((*bus.Client).PublishIfLastSubjectSequenceSent),
		"WithServiceToken":                        reflect.TypeOf(bus.WithServiceToken),
		"WithStoreGate":                           reflect.TypeOf(bus.WithStoreGate),
		"WithDialGate":                            reflect.TypeOf(bus.WithDialGate),
		"ServiceConfig":                           reflect.TypeOf(bus.ServiceConfig{}),
		"ServiceRequest.Respond":                  methodType((*bus.ServiceRequest).Respond),
		"ServiceRequest.Error":                    methodType((*bus.ServiceRequest).Error),
		"Client.HubBuild":                         methodType((*bus.Client).HubBuild),
		"HubGateMaker":                            reflect.TypeOf(bus.HubGateMaker(nil)),
		"NewHubGate":                              reflect.TypeOf(bus.NewHubGate),
		"HubGate.Serving":                         methodType((*bus.HubGate).Serving),
	} {
		if leak := natsType(operation, map[reflect.Type]bool{}); leak != "" {
			t.Errorf("%s names %s", name, leak)
		}
	}
	for name, leaky := range map[string]reflect.Type{
		"Client.Connection":      methodType((*bus.Client).Connection),
		"RequestConfirmedOnConn": reflect.TypeOf(bus.RequestConfirmedOnConn),
	} {
		if natsType(leaky, map[reflect.Type]bool{}) == "" {
			t.Errorf("control: the reading finds no nats-io type in %s", name)
		}
	}
}

func methodType(method any) reflect.Type {
	typ := reflect.TypeOf(method)
	in := make([]reflect.Type, 0, typ.NumIn()-1)
	for i := 1; i < typ.NumIn(); i++ {
		in = append(in, typ.In(i))
	}
	out := make([]reflect.Type, 0, typ.NumOut())
	for i := range typ.NumOut() {
		out = append(out, typ.Out(i))
	}
	return reflect.FuncOf(in, out, typ.IsVariadic())
}

func natsType(typ reflect.Type, seen map[reflect.Type]bool) string {
	if seen[typ] || typ == reflect.TypeOf((*bus.Client)(nil)).Elem() {
		return ""
	}
	seen[typ] = true
	if strings.HasPrefix(typ.PkgPath(), "github.com/nats-io/") {
		return typ.String()
	}
	var inner []reflect.Type
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Chan:
		inner = append(inner, typ.Elem())
	case reflect.Map:
		inner = append(inner, typ.Key(), typ.Elem())
	case reflect.Func:
		for i := range typ.NumIn() {
			inner = append(inner, typ.In(i))
		}
		for i := range typ.NumOut() {
			inner = append(inner, typ.Out(i))
		}
	case reflect.Interface:
		for i := range typ.NumMethod() {
			inner = append(inner, typ.Method(i).Type)
		}
	case reflect.Struct:
		for i := range typ.NumField() {
			if field := typ.Field(i); field.IsExported() {
				inner = append(inner, field.Type)
			}
		}
	}
	for _, next := range inner {
		if leak := natsType(next, seen); leak != "" {
			return leak
		}
	}
	return ""
}
