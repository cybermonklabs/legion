package core

import "reflect"

// ClearColumns sets each of the columns, given by their addresses, to its zero value.
func ClearColumns(columns ...any) {
	for _, column := range columns {
		reflect.ValueOf(column).Elem().SetZero()
	}
}

// DifferingColumns are the columns in which two rows of one name serve a request differently. What
// only describes a row, and the functions of its handlers, don't count.
func DifferingColumns(left, right RouteRow) []string {
	for _, row := range []*RouteRow{&left, &right} {
		ClearColumns(&row.Handler, &row.Description, &row.CLI, &row.NoCommand, &row.Versions, &row.By, &row.Cases, &row.DryRun)
	}
	var columns []string
	one, other := reflect.ValueOf(left), reflect.ValueOf(right)
	for index := range one.NumField() {
		if !alike(one.Field(index), other.Field(index)) {
			columns = append(columns, one.Type().Field(index).Name)
		}
	}
	return columns
}

func alike(one, other reflect.Value) bool {
	if one.Type() == reflect.TypeFor[reflect.Type]() {
		return one.Equal(other)
	}
	switch one.Kind() {
	case reflect.Interface:
		if one.IsNil() || other.IsNil() {
			return one.IsNil() == other.IsNil()
		}
		return one.Elem().Type() == other.Elem().Type() && alike(one.Elem(), other.Elem())
	case reflect.Map:
		for _, key := range one.MapKeys() {
			if value := other.MapIndex(key); !value.IsValid() || !alike(one.MapIndex(key), value) {
				return false
			}
		}
		return one.Len() == other.Len()
	case reflect.Func:
		return one.IsNil() == other.IsNil()
	case reflect.Struct:
		for index := range one.NumField() {
			if !alike(one.Field(index), other.Field(index)) {
				return false
			}
		}
		return true
	case reflect.Pointer:
		if one.IsNil() || other.IsNil() {
			return one.IsNil() == other.IsNil()
		}
		return alike(one.Elem(), other.Elem())
	case reflect.Slice:
		if one.Len() != other.Len() {
			return false
		}
		for index := range one.Len() {
			if !alike(one.Index(index), other.Index(index)) {
				return false
			}
		}
		return true
	default:
		return one.Equal(other)
	}
}
