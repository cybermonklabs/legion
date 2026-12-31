package main

import "encoding/json"

func jsonOf(value any) (json.RawMessage, error) { return json.Marshal(value) }
