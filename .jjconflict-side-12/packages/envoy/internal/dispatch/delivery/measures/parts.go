package measures

import "time"

type DayPart struct {
	Series         string             `json:"series"`
	Day            time.Time          `json:"day"`
	N              int                `json:"n"`
	Sum            *float64           `json:"sum"`
	Num            *float64           `json:"num"`
	Den            *float64           `json:"den"`
	Max            *float64           `json:"max"`
	Samples        []float64          `json:"samples"`
	Counts         map[string]float64 `json:"counts"`
	LastValue      *float64           `json:"last_value"`
	LastAt         *time.Time         `json:"last_at"`
	LastRecordedAt *time.Time         `json:"last_recorded_at"`
	LastReading    string             `json:"last_reading"`
	ViaRepository  int                `json:"via_repository"`
}

const (
	SeriesDeploys    = "deploys"
	SeriesRuns       = "runs"
	SeriesPRs        = "prs"
	SeriesPerDeploy  = "per_deploy"
	SeriesUpperBound = "upper_bound"
	SeriesPerPR      = "per_pr"
	SeriesMinutes    = "minutes"
	JobSeriesPrefix  = "job:"
)

const (
	CountWithPRs   = "with_prs"
	CountCancelled = "cancelled"
	CountSuccess   = "success"
	CountFailure   = "failure"
	CountPending   = "pending"
	CountRejected  = "rejected"
	CountReverts   = "reverts"
)

func CountPart(day time.Time, series string, count int, counts map[string]float64) DayPart {
	sum := float64(count)
	return DayPart{Series: series, Day: day, N: count, Sum: &sum, Counts: counts}
}

func RatioPart(day time.Time, series string, numerator, denominator int, counts map[string]float64) DayPart {
	num, den := float64(numerator), float64(denominator)
	return DayPart{Series: series, Day: day, N: denominator, Num: &num, Den: &den, Counts: counts}
}

func SamplesPart(day time.Time, series string, samples []float64, counts map[string]float64) DayPart {
	part := DayPart{Series: series, Day: day, N: len(samples), Samples: samples, Counts: counts}
	if part.Samples == nil {
		part.Samples = []float64{}
	}
	sum, largest := 0.0, 0.0
	for i, value := range samples {
		sum += value
		if i == 0 || value > largest {
			largest = value
		}
	}
	if len(samples) > 0 {
		part.Max = &largest
	}
	part.Sum = &sum
	return part
}

type Folded struct {
	Parts         int
	Sum, Num, Den float64
	Counts        map[string]float64
}

func FoldSeries(parts []DayPart, series string) Folded {
	var f Folded
	for _, part := range parts {
		if part.Series != series {
			continue
		}
		f.Parts++
		f.Sum += ValueOrZero(part.Sum)
		f.Num += ValueOrZero(part.Num)
		f.Den += ValueOrZero(part.Den)
		for name, count := range part.Counts {
			if f.Counts == nil {
				f.Counts = map[string]float64{}
			}
			f.Counts[name] += count
		}
	}
	return f
}

func (f Folded) share() *float64 {
	if f.Den == 0 {
		return nil
	}
	return new(f.Num / f.Den)
}

func partsByDay(parts []DayPart) map[string][]DayPart {
	byDay := map[string][]DayPart{}
	for _, part := range parts {
		key := utcDay(part.Day)
		byDay[key] = append(byDay[key], part)
	}
	return byDay
}

func ValueOrZero(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}
