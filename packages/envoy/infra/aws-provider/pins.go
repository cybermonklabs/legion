// Package awsprovider is the manifest of the corrected aws plugin that build.sh builds, pins.json,
// embedded so that the components and the build read one record of the plugin's version.
package awsprovider

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed pins.json
var pinsJSON []byte

// Pins are the fields of pins.json that Go code reads.
type Pins struct {
	Package   string `json:"package"`
	Version   string `json:"version"`
	PulumiAWS struct {
		Tag string `json:"tag"`
	} `json:"pulumiAWS"`
}

var pins = parse(pinsJSON)

func parse(raw []byte) Pins {
	var p Pins
	if err := json.Unmarshal(raw, &p); err != nil {
		panic(fmt.Sprintf("aws-provider/pins.json: %v", err))
	}
	if p.Version == "" {
		panic("aws-provider/pins.json holds no version")
	}
	return p
}

// Read returns the fields of the embedded pins.json.
func Read() Pins { return pins }
