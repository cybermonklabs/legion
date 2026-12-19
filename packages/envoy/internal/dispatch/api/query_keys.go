package api

import (
	"net/url"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// queryKeysOf is the keys params, a route's query struct, declares: each field's `query` tag.
func queryKeysOf(params any) []string {
	structure := reflect.TypeOf(params)
	keys := make([]string, 0, structure.NumField())
	for index := range structure.NumField() {
		if key, tagged := structure.Field(index).Tag.Lookup("query"); tagged {
			keys = append(keys, key)
		}
	}
	return keys
}

// oneValueQueryKeys is the keys params, a route's query struct, declares for one value: the
// `query` tag of each field that is no list, in the order params declares them. A list field is a
// key the route takes any number of values of.
func oneValueQueryKeys(params any) []string {
	structure := reflect.TypeOf(params)
	keys := make([]string, 0, structure.NumField())
	for index := range structure.NumField() {
		field := structure.Field(index)
		if key, tagged := field.Tag.Lookup("query"); tagged && field.Type.Kind() != reflect.Slice {
			keys = append(keys, key)
		}
	}
	return keys
}

// repeatedQueryKey refuses a query naming more than once a key of oneValue: 400 INVALID_QUERY
// naming the first such key in the order oneValue gives them, nil where none is. The route layer
// (refuseRepeatedQueryKeys) passes it each key the query repeats that its route does not declare a
// list, an undeclared key among them, so no handler answers a repeat with its first value.
func repeatedQueryKey(query url.Values, oneValue []string) error {
	for _, key := range oneValue {
		if err := namedOnce(query, key); err != nil {
			return err
		}
	}
	return nil
}

// namedOnce refuses a query naming key more than once: 400 INVALID_QUERY naming the key, how many
// times the query names it, and that the route does not declare it a list, which holds for a
// one-value key and for an undeclared one alike; nil where the query names the key once or not
// at all.
func namedOnce(query url.Values, key string) error {
	if named := len(query[key]); named > 1 {
		return errorf(apicode.InvalidQuery, "%q is named %d times, and this route does not declare it a list", key, named)
	}
	return nil
}
