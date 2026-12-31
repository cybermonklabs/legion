package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"mime"

	"net/http"
	"net/url"

	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type PageQuery = routing.PageQuery

const (
	DefaultListLimit = 50
	MaxListLimit     = 200
)

type QueryFilter[T any] = routing.QueryFilter[T]

const QueryNone = "none"

// ClosedSets holds the values of each set that a field's closedset tag names. The /api/v2 decoder
// takes these values alone in a query key with the tag. The /api/v2 OpenAPI document lists them for
// each tagged field, without null for a field tagged `required:"true"`, and the /api/v1 document lists them
// where the tag ends in ",v1".
var ClosedSets = map[string][]string{
	"issue_status":     model.IssueStatuses,
	"ask_state":        pmdoc.AskStateChoices,
	"ask_state_or_all": slices.Concat(pmdoc.AskStateChoices, []string{asks.StateAll}),
	"all_or_ask_state": slices.Concat([]string{asks.StateAll}, pmdoc.AskStateChoices),
	"urgency":          pmdoc.AskUrgencyChoices,
	"urgency_filter":   slices.Concat(pmdoc.AskUrgencyChoices, []string{QueryNone}),
}

type queryFilterParts interface {
	FilterParts() (set, none *bool, value reflect.Value)
}

type QuerySort = routing.QuerySort

type UploadFile struct {
	Name        string
	ContentType string
	Content     []byte
}

type V2Request struct {
	Query     any                        `json:"-" dispatch:"private"`
	Values    map[string][]string        `json:"-" dispatch:"private"`
	Body      any                        `json:"-" dispatch:"private"`
	BodyRead  bool                       `json:"-" dispatch:"private"`
	Delegated bool                       `json:"-" dispatch:"private"`
	Members   map[string]json.RawMessage `json:"-" dispatch:"private"`
	Raw       []byte                     `json:"-" dispatch:"private"`
	File      *UploadFile                `json:"-" dispatch:"private"`
}

type V2RequestKey struct{}

func DecodedV2(r *http.Request) (*V2Request, bool) {
	decoded, ok := r.Context().Value(V2RequestKey{}).(*V2Request)
	return decoded, ok
}

func V2Query[T any](r *http.Request) T {
	decoded, ok := DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("v2Query[%T]: the decoder read no query of %s %s: only the handler of a route it reads reads one", *new(T), r.Method, r.Pattern))
	}
	query, ok := decoded.Query.(T)
	if !ok {
		panic(fmt.Sprintf("v2Query[%T]: the row of %s %s declares its query as %T", *new(T), r.Method, r.Pattern, decoded.Query))
	}
	return query
}

func V2QueryValues(r *http.Request) url.Values {
	decoded, ok := DecodedV2(r)
	if !ok {
		panic(fmt.Sprintf("v2QueryValues: the decoder read no query of %s %s: only the handler of a route it reads reads one", r.Method, r.Pattern))
	}
	return decoded.Values
}

func V2Body[T any](r *http.Request) T {
	body, ok := V2BodyArm(r).(T)
	if !ok {
		panic(fmt.Sprintf("v2Body[%T]: the body of this request to %s %s was decoded as %T", *new(T), r.Method, r.Pattern, V2BodyArm(r)))
	}
	return body
}

func V2BodyArm(r *http.Request) any {
	decoded, ok := DecodedV2(r)
	if !ok || !decoded.BodyRead {
		panic(fmt.Sprintf("v2BodyArm: the decoder read no body of %s %s: only a route it reads that declares one has one", r.Method, r.Pattern))
	}
	return decoded.Body
}

func V2BodyBytes(r *http.Request) []byte {
	decoded, ok := DecodedV2(r)
	if !ok || !decoded.BodyRead {
		panic(fmt.Sprintf("v2BodyBytes: the decoder read no body of %s %s", r.Method, r.Pattern))
	}
	return decoded.Raw
}

func v2Upload(r *http.Request) *UploadFile {
	decoded, ok := DecodedV2(r)
	if !ok || !decoded.BodyRead {
		panic(fmt.Sprintf("v2Upload: the decoder read no upload of %s %s", r.Method, r.Pattern))
	}
	return decoded.File
}

func RequestSession(r *http.Request) string {
	return strings.TrimSpace(RequestSessionSent(r))
}

func RequestSessionSent(r *http.Request) string {
	if request, decoded := DecodedV2(r); decoded {
		return request.SessionSent()
	}
	return r.URL.Query().Get("session")
}

func (request *V2Request) SessionSent() string {
	if values := request.Values["session"]; len(values) > 0 {
		return values[0]
	}
	return ""
}

func (route ApiRoute) v2Bound() bool {
	return route.Version == ApiV2 && route.Decoded()
}

func (route ApiRoute) Decoded() bool {
	return route.Columns && !route.OfINFRA979
}

type QueryKeyUnknownBody struct {
	Code     string   `json:"code"`
	Error    string   `json:"error"`
	Key      string   `json:"key"`
	Declared []string `json:"declared"`
}

type QueryFieldKind int

const (
	QueryOne QueryFieldKind = iota
	QueryOptional
	QueryList
	QueryFilterValue
	QuerySortValue
	QueryLimit
	QueryOffset
)

type QueryField struct {
	Key         string
	Index       []int
	Kind        QueryFieldKind
	Required    bool
	Scalar      reflect.Type
	Comma       bool
	Enum        []string
	Fallback    reflect.Value
	HasFallback bool
	Min, Max    *int64
	Renders     []string
	exactTime   bool
}

type QuerySchema struct {
	Type      reflect.Type
	Fields    []QueryField
	Rendering *QueryField
}

// TimeType is the type a query value is read into as an RFC3339 time.
func TimeType() reflect.Type { return reflect.TypeFor[time.Time]() }

var exactQueryTimeShape = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$`)

func querySortType() reflect.Type { return reflect.TypeFor[QuerySort]() }

func queryFilterPartsType() reflect.Type { return reflect.TypeFor[queryFilterParts]() }

var v2QuerySchemas sync.Map // reflect.Type -> func() (QuerySchema, error)

func V2QuerySchemaFor(typ reflect.Type) (QuerySchema, error) {
	if typ == nil {
		return QuerySchema{}, nil
	}
	schema, ok := v2QuerySchemas.Load(typ)
	if !ok {
		schema, _ = v2QuerySchemas.LoadOrStore(typ, sync.OnceValues(func() (QuerySchema, error) {
			return CompileQuery(typ)
		}))
	}
	return schema.(func() (QuerySchema, error))()
}

func CompileV2Query(query any) (QuerySchema, error) {
	return V2QuerySchemaFor(reflect.TypeOf(query))
}

func CompileQuery(typ reflect.Type) (QuerySchema, error) {
	if typ.Kind() != reflect.Struct {
		return QuerySchema{}, fmt.Errorf("%s is no struct: a query is a zero value of a struct whose fields carry query tags", typ)
	}
	schema := QuerySchema{Type: typ}
	if err := schema.collect(typ, nil); err != nil {
		return QuerySchema{}, fmt.Errorf("%s: %w", typ, err)
	}
	slices.SortFunc(schema.Fields, func(left, right QueryField) int { return strings.Compare(left.Key, right.Key) })
	for index := 1; index < len(schema.Fields); index++ {
		if schema.Fields[index].Key == schema.Fields[index-1].Key {
			return QuerySchema{}, fmt.Errorf("%s declares the query key %q twice", typ, schema.Fields[index].Key)
		}
	}
	for index := range schema.Fields {
		field := &schema.Fields[index]
		if len(field.Renders) == 0 {
			continue
		}
		if schema.Rendering != nil {
			return QuerySchema{}, fmt.Errorf("%s declares renders on the query keys %q and %q: one include names the members that render each listed row", typ, schema.Rendering.Key, field.Key)
		}
		schema.Rendering = field
	}
	if _, pages := schema.Field("limit"); schema.Rendering != nil && !pages {
		return QuerySchema{}, fmt.Errorf("%s declares renders on the query key %q and takes no limit: only a list (pageQuery) holds its page to includedPageMax", typ, schema.Rendering.Key)
	}
	return schema, nil
}

func (schema *QuerySchema) collect(typ reflect.Type, index []int) error {
	for position := range typ.NumField() {
		field := typ.Field(position)
		at := append(slices.Clone(index), position)
		tag, tagged := field.Tag.Lookup("query")
		if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
			if err := schema.collect(field.Type, at); err != nil {
				return err
			}
			continue
		}
		if !apiform.OnWire(field) {
			continue
		}
		if !tagged {
			return fmt.Errorf("field %s carries no query tag", field.Name)
		}
		compiled, err := compileQueryField(field, tag)
		if err != nil {
			return fmt.Errorf("field %s: %w", field.Name, err)
		}
		compiled.Index = at
		schema.Fields = append(schema.Fields, compiled)
	}
	return nil
}

func compileQueryField(field reflect.StructField, tag string) (QueryField, error) {
	key, option, _ := strings.Cut(tag, ",")
	compiled := QueryField{Key: key, Comma: option == "comma", Required: field.Tag.Get("required") == "true"}
	switch {
	case key == "" || key == "-":
		return QueryField{}, errors.New("its query tag names no key")
	case key == "session":
		return QueryField{}, errors.New("session is declared once for every /api/v2 route the decoder reads, and the /api/v1 path of a row it reads, beside the row's own keys; a row's query does not declare it")
	case option != "" && option != "comma":
		return QueryField{}, fmt.Errorf("its query tag's option %q is none the decoder reads (comma)", option)
	}
	if values, ok := field.Tag.Lookup("enum"); ok {
		compiled.Enum = strings.Split(values, ",")
	}
	if name, ok := field.Tag.Lookup("closedset"); ok {
		values, known := ClosedSets[name]
		switch {
		case compiled.Enum != nil:
			return QueryField{}, errors.New("a query key lists its values in an enum tag or names their set in a closedset tag, and this one has both")
		case !known:
			return QueryField{}, fmt.Errorf("its closedset tag names %q, which is no set of ClosedSets", name)
		}
		compiled.Enum = values
	}
	if members, ok := field.Tag.Lookup("renders"); ok {
		if field.Type.Kind() != reflect.Slice {
			return QueryField{}, errors.New("renders names the include members that render each listed row, and this field is no list (a slice)")
		}
		compiled.Renders = strings.Split(members, ",")
		for _, member := range compiled.Renders {
			if !slices.Contains(compiled.Enum, member) {
				return QueryField{}, fmt.Errorf("renders names %q, which its enum %q does not hold", member, strings.Join(compiled.Enum, ","))
			}
		}
	}
	typ := field.Type
	if exact, present := field.Tag.Lookup("exact_time"); present {
		if exact != "true" || (typ != TimeType() && typ != reflect.PointerTo(TimeType())) {
			return QueryField{}, errors.New(`exact_time:"true" applies to time.Time and *time.Time query fields`)
		}
		compiled.exactTime = true
	}
	switch {
	case key == "limit" || key == "offset":
		if typ.Kind() != reflect.Int || field.Tag.Get("default") != "" || field.Tag.Get("min") != "" || field.Tag.Get("max") != "" || compiled.Enum != nil {
			return QueryField{}, fmt.Errorf("%s is an int with no tags of its own: the row's List bounds hold it (pageQuery)", key)
		}
		compiled.Kind, compiled.Scalar = QueryLimit, typ
		if key == "offset" {
			compiled.Kind = QueryOffset
		}
		return compiled, nil
	case typ == querySortType() || key == "sort":
		return compileQuerySort(compiled, field)
	case reflect.PointerTo(typ).Implements(queryFilterPartsType()):
		compiled.Kind = QueryFilterValue
		_, _, value := reflect.New(typ).Interface().(queryFilterParts).FilterParts()
		compiled.Scalar = value.Type()
	case typ.Kind() == reflect.Pointer:
		compiled.Kind, compiled.Scalar = QueryOptional, typ.Elem()
	case typ.Kind() == reflect.Slice:
		compiled.Kind, compiled.Scalar = QueryList, typ.Elem()
	default:
		compiled.Kind, compiled.Scalar = QueryOne, typ
	}
	if compiled.Comma && compiled.Kind != QueryList {
		return QueryField{}, errors.New("only a slice is a comma list")
	}
	if !queryScalar(compiled.Scalar) {
		return QueryField{}, fmt.Errorf("its values are %s: the decoder reads string, bool, int, int64 and time.Time", compiled.Scalar)
	}
	if compiled.Enum != nil && compiled.Scalar.Kind() != reflect.String {
		return QueryField{}, errors.New("an enum holds a string, and its values are no string")
	}
	for _, bound := range []struct {
		tag  string
		into **int64
	}{{"min", &compiled.Min}, {"max", &compiled.Max}} {
		raw, ok := field.Tag.Lookup(bound.tag)
		if !ok {
			continue
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || compiled.Scalar.Kind() == reflect.String || compiled.Scalar.Kind() == reflect.Bool || compiled.Scalar == TimeType() {
			return QueryField{}, fmt.Errorf("%s:%q bounds an integer, and this one is no integer or bounds none", bound.tag, raw)
		}
		*bound.into = &parsed
	}
	if fallback, ok := field.Tag.Lookup("default"); ok {
		if compiled.Kind != QueryOne {
			return QueryField{}, errors.New("only a field of one value takes a default: a pointer, a slice and a filter are absent where the query leaves them out")
		}
		value := reflect.New(compiled.Scalar).Elem()
		if err := compiled.parse(fallback, value); err != nil {
			return QueryField{}, fmt.Errorf("its default %q is none of its values: %w", fallback, err)
		}
		compiled.Fallback, compiled.HasFallback = value, true
	}
	return compiled, nil
}

func compileQuerySort(compiled QueryField, field reflect.StructField) (QueryField, error) {
	switch {
	case field.Type != querySortType() || compiled.Key != "sort":
		return QueryField{}, errors.New("a list's order is a QuerySort under the one key sort (R1.6)")
	case compiled.Comma:
		return QueryField{}, errors.New("a sort names one field")
	case len(compiled.Enum) == 0:
		return QueryField{}, errors.New("a sort lists the fields it orders by in an enum tag")
	}
	compiled.Kind, compiled.Scalar = QuerySortValue, querySortType()
	fallback, ok := field.Tag.Lookup("default")
	if !ok {
		return QueryField{}, errors.New("a sort names the order a query that names none is answered in, in a default tag (R1.6)")
	}
	value := reflect.New(querySortType()).Elem()
	if err := compiled.parse(fallback, value); err != nil {
		return QueryField{}, fmt.Errorf("its default %q: %w", fallback, err)
	}
	compiled.Fallback, compiled.HasFallback = value, true
	return compiled, nil
}

func queryScalar(typ reflect.Type) bool {
	if typ == TimeType() {
		return true
	}
	switch typ.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int64:
		return true
	}
	return false
}

func (schema QuerySchema) Declared() []string {
	keys := []string{"session"}
	for _, field := range schema.Fields {
		keys = append(keys, field.Key)
	}
	slices.Sort(keys)
	return keys
}

func (schema QuerySchema) Field(key string) (QueryField, bool) {
	at, found := slices.BinarySearchFunc(schema.Fields, key, func(field QueryField, key string) int {
		return strings.Compare(field.Key, key)
	})
	if !found {
		return QueryField{}, false
	}
	return schema.Fields[at], true
}

// QueryRefusal is a query the query model refuses: the code and the message the decoder answers
// it with (readQuery), the refusal errorf makes of them.
type QueryRefusal struct {
	Code    apicode.Code
	Message string
}

func (refusal *QueryRefusal) Error() string { return refusal.Message }

func queryRefusalf(code apicode.Code, format string, args ...any) *QueryRefusal {
	return &QueryRefusal{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (field QueryField) Decode(values []string, present bool, into reflect.Value, bounds ListBounds) ([]string, *QueryRefusal) {
	switch field.Kind {
	case QueryLimit:
		return values, field.decodeLimit(values, present, into, bounds)
	case QueryOffset:
		if !present {
			return nil, nil
		}
		offset, err := strconv.ParseInt(SoleValue(values), 10, 0)
		if len(values) != 1 || err != nil || offset < 0 {
			return nil, queryRefusalf(apicode.InvalidOffset, "offset must be one integer of 0 or more")
		}
		into.SetInt(offset)
		return values, nil
	case QueryList:
		if !present {
			return nil, nil
		}
		var members []string
		for _, value := range values {
			if field.Comma {
				members = append(members, strings.Split(value, ",")...)
			} else {
				members = append(members, value)
			}
		}
		list := reflect.MakeSlice(into.Type(), len(members), len(members))
		for index, member := range members {
			if err := field.parse(member, list.Index(index)); err != nil {
				return nil, err
			}
		}
		into.Set(list)
		return members, nil
	}
	if !present {
		if field.HasFallback {
			into.Set(field.Fallback)
		}
		return nil, nil
	}
	if len(values) != 1 {
		return nil, queryRefusalf(apicode.InvalidQuery, "%s is given %d times; it takes one value", field.Key, len(values))
	}
	switch field.Kind {
	case QueryOptional:
		value := reflect.New(field.Scalar)
		if err := field.parse(values[0], value.Elem()); err != nil {
			return nil, err
		}
		into.Set(value)
	case QueryFilterValue:
		set, none, value := into.Addr().Interface().(queryFilterParts).FilterParts()
		*set = true
		if values[0] == QueryNone {
			*none = true
		} else if err := field.parse(values[0], value); err != nil {
			return nil, err
		}
	default:
		if err := field.parse(values[0], into); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func (field QueryField) decodeLimit(values []string, present bool, into reflect.Value, bounds ListBounds) *QueryRefusal {
	least, fallback, most := bounds.Limits()
	if !present {
		into.SetInt(int64(fallback))
		return nil
	}
	limit, err := strconv.ParseInt(SoleValue(values), 10, 0)
	switch {
	case bounds.Whole && (len(values) != 1 || err != nil || limit < int64(least)):
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer of 1 or more")
	case !bounds.Whole && (len(values) != 1 || err != nil || limit < int64(least) || limit > int64(most)):
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer from %d to %d", least, most)
	}
	into.SetInt(limit)
	return nil
}

func (schema QuerySchema) HoldIncludedPage(query reflect.Value, values map[string][]string, bounds ListBounds) *QueryRefusal {
	if schema.Rendering == nil {
		return nil
	}
	var named []string
	for _, member := range schema.Rendering.Renders {
		if slices.Contains(values[schema.Rendering.Key], member) {
			named = append(named, member)
		}
	}
	if len(named) == 0 {
		return nil
	}
	field, _ := schema.Field("limit")
	limit := query.FieldByIndex(field.Index)
	switch _, given := values["limit"]; {
	case given && limit.Int() > IncludedPageMax:
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer from 1 to %d with %s%s",
			IncludedPageMax, includeMembersText(named, "and"), RendersEachRowText(named))
	case !given:
		limit.SetInt(int64(IncludedPageDefault(bounds)))
	}
	return nil
}

func SoleValue(values []string) string {
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func (field QueryField) parse(raw string, into reflect.Value) *QueryRefusal {
	switch {
	case into.Type() == querySortType():
		name, descending := strings.CutPrefix(raw, "-")
		if !slices.Contains(field.Enum, name) {
			return queryRefusalf(apicode.InvalidQuery, "sort takes one of %s, each ascending, or descending after a -", strings.Join(field.Enum, ", "))
		}
		into.Set(reflect.ValueOf(QuerySort{Field: name, Descending: descending}))
	case field.exactTime:
		at, leap := parseExactQueryTime(raw)
		if leap {
			return queryRefusalf(apicode.InvalidQuery, "leap seconds are not supported")
		}
		if at == nil {
			return queryRefusalf(apicode.InvalidQuery, "%s must be an RFC3339 time, such as 2026-11-17T09:00:00Z", field.Key)
		}
		into.Set(reflect.ValueOf(at.UTC()))
	case into.Type() == TimeType():
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return queryRefusalf(apicode.InvalidQuery, "%s must be an RFC3339 time, such as 2026-11-17T09:00:00Z", field.Key)
		}
		into.Set(reflect.ValueOf(at.UTC()))
	case into.Kind() == reflect.String:
		if field.Enum != nil && !slices.Contains(field.Enum, raw) {
			return queryRefusalf(apicode.InvalidQuery, "%s takes %s; %q is none of them", field.Key, strings.Join(field.Enum, ", "), raw)
		}
		into.SetString(raw)
	case into.Kind() == reflect.Bool:
		switch raw {
		case "true", "false":
			into.SetBool(raw == "true")
		default:
			return queryRefusalf(apicode.InvalidQuery, "%s takes true or false", field.Key)
		}
	default:
		number, err := strconv.ParseInt(raw, 10, into.Type().Bits())
		if err != nil || (field.Min != nil && number < *field.Min) || (field.Max != nil && number > *field.Max) {
			return queryRefusalf(apicode.InvalidQuery, "%s must be %s", field.Key, field.integerRange())
		}
		into.SetInt(number)
	}
	return nil
}

func parseExactQueryTime(raw string) (*time.Time, bool) {
	raw = strings.ToUpper(raw)
	if !exactQueryTimeShape.MatchString(raw) {
		return nil, false
	}
	leap := raw[17:19] == "60"
	clock := raw
	if leap {
		clock = raw[:17] + "59" + raw[19:]
	}
	at, err := time.Parse(time.RFC3339, clock)
	if err != nil || leap {
		return nil, err == nil && leap
	}
	_, fraction, _ := strings.Cut(raw, ".")
	if zone := strings.IndexAny(fraction, "Z+-"); zone >= 0 {
		fraction = fraction[:zone]
	}
	if len(strings.TrimRight(fraction, "0")) > 9 {
		return nil, false
	}
	return &at, false
}

func (field QueryField) integerRange() string {
	switch {
	case field.Min != nil && field.Max != nil:
		return fmt.Sprintf("an integer from %d to %d", *field.Min, *field.Max)
	case field.Min != nil:
		return fmt.Sprintf("an integer of %d or more", *field.Min)
	case field.Max != nil:
		return fmt.Sprintf("an integer of %d or less", *field.Max)
	}
	return "an integer"
}

func PatternNames(pattern, name string) bool {
	return slices.Contains(PatternWildcards(pattern), name)
}

func JsonContentTypeRefusal(r *http.Request) *apicode.Refused {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (contentType != "application/json" && !strings.HasSuffix(contentType, "+json")) {
		return Errorf(apicode.JSONContentType, "JSON mutations require Content-Type application/json")
	}
	return nil
}

func ReadBounded(r *http.Request, limit RouteBodyLimit) ([]byte, error) {
	data, err := io.ReadAll(http.MaxBytesReader(MaxBytesDiscarder{}, r.Body, limit.Bytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, BodyLimitRefusal(limit)
	case err != nil:
		return nil, UnreadableBody(r, err)
	}
	return data, nil
}
