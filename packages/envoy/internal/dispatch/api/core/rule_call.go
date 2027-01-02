package core

type RuleStep struct {
	Route    *ApiRoute  `json:"-" dispatch:"private"`
	Path     PathValues `json:"-" dispatch:"private"`
	SentPath string     `json:"-" dispatch:"private"`
	Decoded  *V2Request `json:"-" dispatch:"private"`
}
