package apicode

var sharedRefusals []Refusal

func shared(name string, code Code) Condition {
	condition := Condition{name}
	sharedRefusals = append(sharedRefusals, Refusal{Condition: condition, Code: code})
	return condition
}
