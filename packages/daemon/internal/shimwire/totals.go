package shimwire

import (
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/steprecord"
)

const (
	TypeModelTotals       = "model_totals"
	TypeModelTotalsResult = "model_totals_result"
	TypeModelTotalsFinal  = "model_totals_final"
	TypeLegionSetModel    = "legion_set_model"
)

const MaxTotalsModels = 4 * steprecord.AnswersMax

type ModelCount struct {
	Model string `json:"model"`
	Calls uint64 `json:"calls"`
}

func ModelName(provider, model string) string {
	if provider == "" {
		return model
	}
	return provider + "/" + model
}

type Totals struct {
	Read        uint64       `json:"read"`
	SetModel    string       `json:"setModel,omitempty"`
	Counts      []ModelCount `json:"counts"`
	OutsideForm uint64       `json:"outsideForm"`
	Overflowed  bool         `json:"overflowed"`
	Unavailable bool         `json:"unavailable,omitempty"`
}

type ModelTotals struct {
	ID string `json:"id"`
}

type ModelTotalsResult struct {
	ID        string        `json:"id"`
	OK        bool          `json:"ok"`
	Error     string        `json:"error,omitempty"`
	Totals    *Totals       `json:"totals,omitempty"`
	StableFor time.Duration `json:"stableForNanos,omitempty"`
}

type ModelTotalsFinal struct {
	Totals Totals `json:"totals"`
}

const ModelTotalsExited = "the harness has exited, and its final totals follow"

type LegionSetModel struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

func (f ModelTotals) MarshalJSON() ([]byte, error) {
	type plain ModelTotals
	return marshalFrame(TypeModelTotals, plain(f))
}

func (f ModelTotalsResult) MarshalJSON() ([]byte, error) {
	type plain ModelTotalsResult
	return marshalFrame(TypeModelTotalsResult, plain(f))
}

func (f ModelTotalsFinal) MarshalJSON() ([]byte, error) {
	type plain ModelTotalsFinal
	return marshalFrame(TypeModelTotalsFinal, plain(f))
}

func (f LegionSetModel) MarshalJSON() ([]byte, error) {
	type plain LegionSetModel
	return marshalFrame(TypeLegionSetModel, plain(f))
}

func (f ModelTotalsResult) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: model_totals_result carries no id", ErrMalformedFrame)
	case f.OK && f.Totals == nil:
		return fmt.Errorf("%w: model_totals_result is ok and carries no totals", ErrMalformedFrame)
	case !f.OK && f.Error == "":
		return fmt.Errorf("%w: model_totals_result refuses with no error", ErrMalformedFrame)
	case f.Totals != nil:
		return f.Totals.check(TypeModelTotalsResult)
	}
	return nil
}

func (f ModelTotalsFinal) Validate() error {
	t := f.Totals
	if !t.Unavailable {
		return t.check(TypeModelTotalsFinal)
	}
	if t.Read != 0 || t.SetModel != "" || t.Counts != nil || t.OutsideForm != 0 || t.Overflowed {
		return fmt.Errorf("%w: model_totals_final is unavailable and carries counted totals", ErrMalformedFrame)
	}
	return nil
}

func (t Totals) check(frameType string) error {
	if t.Unavailable {
		return fmt.Errorf("%w: %s must refuse unavailable totals", ErrMalformedFrame, frameType)
	}
	if t.Read == 0 {
		return fmt.Errorf("%w: %s totals are numbered read 0", ErrMalformedFrame, frameType)
	}
	if len(t.Counts) > MaxTotalsModels {
		return fmt.Errorf("%w: %s totals name %d models, limit %d", ErrMalformedFrame, frameType, len(t.Counts), MaxTotalsModels)
	}
	seen := make(map[string]struct{}, len(t.Counts))
	for _, count := range t.Counts {
		if count.Calls == 0 {
			return fmt.Errorf("%w: %s totals count %q with 0 calls", ErrMalformedFrame, frameType, cutForError(count.Model))
		}
		if _, twice := seen[count.Model]; twice {
			return fmt.Errorf("%w: %s totals name %q twice", ErrMalformedFrame, frameType, cutForError(count.Model))
		}
		seen[count.Model] = struct{}{}
	}
	return nil
}
