package sameoutput

//ci:reads packages/pi-legion/src/sameoutput/clean-detail-inputs.json TestTheOldPluginCleanerAnswersAsTheDaemonCleans reads row 10a's inputs, which the TypeScript comparison test of that directory writes
//ci:reads packages/pi-legion/src/sameoutput/clean-detail-answers.json TestTheOldPluginCleanerAnswersAsTheDaemonCleans reads what the plugin's old cleaner answers for each input

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/capabilities/fixturetext"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// sharedDirectory holds row 10a's two files, which packages/pi-legion/src/sameoutput/
// clean-detail.test.ts writes from the recordings, seed 6472 and the plugin's old cleaner.
var sharedDirectory = filepath.Join("..", "..", "..", "..", "pi-legion", "src", "sameoutput")

// cleanerInput is one input of clean-detail-inputs.json: a text, or a unit repeated until the text
// holds MinimumBytes UTF-8 bytes, as the TypeScript test builds it.
type cleanerInput struct {
	Name         string  `json:"name"`
	Text         *string `json:"text"`
	Unit         string  `json:"unit"`
	MinimumBytes int     `json:"minimum_bytes"`
}

// readShared decodes one file of sharedDirectory into into.
func readShared(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sharedDirectory, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if err := fixturetext.Decode(raw, into); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

// Row 10a of R44: the plugin's old cleaner, moved to packages/pi-legion/src/sameoutput, answers each
// input of clean-detail-inputs.json as the daemon's cleaner does. NewRow keeps what the old copy
// answered, and Normalize shows a row whose detail the old copy cleaned, what the daemon showed
// while the plugin cleaned first, as it shows the raw text the plugin now sends. The row allows no
// difference, so each one fails, naming the input.
func TestTheOldPluginCleanerAnswersAsTheDaemonCleans(t *testing.T) {
	var inputs struct {
		Seed   int            `json:"seed"`
		Inputs []cleanerInput `json:"inputs"`
	}
	var answers struct {
		Answers []struct {
			Name   string `json:"name"`
			Answer string `json:"answer"`
		} `json:"answers"`
	}
	readShared(t, "clean-detail-inputs.json", &inputs)
	readShared(t, "clean-detail-answers.json", &answers)
	if inputs.Seed != 6472 {
		t.Errorf("clean-detail-inputs.json was generated from seed %d, and row 10a's seed is 6472", inputs.Seed)
	}
	if len(answers.Answers) != len(inputs.Inputs) {
		t.Fatalf("clean-detail-answers.json holds %d answers for %d inputs", len(answers.Answers), len(inputs.Inputs))
	}
	generated := 0
	for i, input := range inputs.Inputs {
		old := answers.Answers[i]
		if old.Name != input.Name {
			t.Fatalf("answer %d is %q's, and input %d is %q", i, old.Name, i, input.Name)
		}
		if strings.HasPrefix(input.Name, "generated ") {
			generated++
		}
		text := ""
		switch {
		case input.Text != nil:
			text = *input.Text
		case input.Unit != "" && input.MinimumBytes > 0:
			text = strings.Repeat(input.Unit, (input.MinimumBytes+len(input.Unit)-1)/len(input.Unit))
		default:
			t.Fatalf("%s: the input holds neither a text nor a unit and its length", input.Name)
		}
		if got := capabilities.NewRow(capabilities.GitHub, true, text).Detail; got != old.Answer {
			t.Errorf("%s: the daemon cleans it to\n %q\nand the old plugin cleaner to\n %q", input.Name, got, old.Answer)
		}
		fromOld, _ := capabilities.Normalize([]claim.CapabilityRow{{Name: string(capabilities.GitHub), OK: true, Detail: old.Answer}})
		fromRaw, _ := capabilities.Normalize([]claim.CapabilityRow{{Name: string(capabilities.GitHub), OK: true, Detail: text}})
		if !reflect.DeepEqual(fromOld, fromRaw) {
			t.Errorf("%s: Normalize of what the old cleaner answered keeps\n %+v\nand of the raw text\n %+v", input.Name, fromOld, fromRaw)
		}
	}
	if generated < 1000 {
		t.Errorf("clean-detail-inputs.json holds %d generated inputs, and row 10a asks for 1,000", generated)
	}
	t.Logf("%d inputs, %d of them generated from seed %d: the daemon's cleaner answers each as the old plugin cleaner did", len(inputs.Inputs), generated, inputs.Seed)
}
