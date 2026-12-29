package copyrules

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const publisherSourceFixture = "../../../contracts/fixtures/envoy-native/publisher-source.json"

func TestTheSourceCheckRefusesEachSourceTheTableDoesNotAllowOnItsOrigin(t *testing.T) {
	t.Parallel()
	var fixture struct {
		TableVersion int `json:"table_version"`
		Vectors      []struct {
			Source        string `json:"source"`
			OriginSubject string `json:"origin_subject"`
			Allowed       bool   `json:"allowed"`
		} `json:"vectors"`
	}
	data, err := os.ReadFile(publisherSourceFixture)
	if err != nil {
		t.Fatalf("read %s: %v", publisherSourceFixture, err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode %s: %v", publisherSourceFixture, err)
	}
	if fixture.TableVersion != native.PublisherSourceTableVersion {
		t.Fatalf("UNKNOWN: %s is written for table version %d, and native's table is version %d", publisherSourceFixture, fixture.TableVersion, native.PublisherSourceTableVersion)
	}
	refused := 0
	for _, vector := range fixture.Vectors {
		want := native.ForgedSourceReason
		if vector.Allowed {
			want = ""
		} else {
			refused++
		}
		if got := SourceRefusal(vector.Source, vector.OriginSubject); got != want {
			t.Errorf("SourceRefusal(%q, %q) = %q, want %q", vector.Source, vector.OriginSubject, got, want)
		}
	}
	if len(fixture.Vectors) < 36 || refused == 0 || refused == len(fixture.Vectors) {
		t.Fatalf("UNKNOWN: %s holds %d vectors, %d of them refused; want the shared set, with rows of each answer", publisherSourceFixture, len(fixture.Vectors), refused)
	}
}
