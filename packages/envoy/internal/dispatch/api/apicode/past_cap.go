package apicode

// PastLength names how far a text field is over its cap so one trim lands:
// "<field> is N characters over the M-character limit (L/M)". A handler that measures a field itself
// counts UTF-16 units (text.Units16), and Huma counts characters for a maxLength.
func PastLength(field string, length, limit int) *Refused {
	return Refuse(CapExceeded,
		"%s is %d characters over the %d-character limit (%d/%d)", field, length-limit, limit, length, limit)
}

// PastCount is PastLength for item counts (options, labels), under the code of the
// field it counts.
func PastCount(code Code, field string, count, limit int) *Refused {
	return Refuse(code,
		"%s is %d over the %d-item limit (%d/%d)", field, count-limit, limit, count, limit)
}
