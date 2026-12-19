package main

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/wordrecords"
)

func (startup *startupState) prepareWordRecords() error {
	records, err := newWordRecords(startup.boot.Writing, startup.pacer, startup.database)
	if err != nil {
		return err
	}
	startup.wordRecords = records
	return nil
}

// newWordRecords is the records job's configuration, nil where its settings turn the job off. It
// joins the existing pacer without reading a key or calling a model. Its Horizon is left to the
// caller: the API's one horizon exists only once the server is built.
func newWordRecords(cfg writingSettings, pacer *modelpace.Pacer, database *store.Store) (*wordrecords.Config, error) {
	switch {
	case !cfg.WordRecords:
		slog.Info("dispatch: the records of the words people ask about are off", "setting", "DISPATCH_WORD_RECORDS")
		return nil, nil
	case cfg.WordRecordsModel.Kind == "":
		slog.Info("dispatch: the records of the words people ask about are off: the records job's model group is unset", "setting", wordRecordsModelSpec.prefix+"KIND")
		return nil, nil
	}
	model, err := cfg.WordRecordsModel.agentloopModel()
	if err != nil {
		return nil, fmt.Errorf("the records job's model: %w", err)
	}
	pace, err := cfg.WordRecordsModel.pace(pacer)
	if err != nil {
		return nil, fmt.Errorf("the records job's model: %w", err)
	}
	slog.Info("dispatch: records the words people ask agents about", "kind", cfg.WordRecordsModel.Kind,
		"deployment", cfg.WordRecordsModel.Deployment, "stand_in", cfg.WordRecordsModel.StandIn,
		"from", cfg.WordRecordsFrom.Format(time.RFC3339))
	return &wordrecords.Config{
		Store:      database,
		Classifier: wordrecords.Classifier{Model: model, Pace: pace},
		From:       cfg.WordRecordsFrom,
	}, nil
}
