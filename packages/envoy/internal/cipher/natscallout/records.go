package natscallout

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/programrecords"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func openRecords(settings Settings, deps Deps, fits func(Deps) error) (*programrecords.Source, error) {
	log := deps.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	services := config.RecordServicesOf(settings.Services)
	return programrecords.Open(programrecords.Settings{
		Path: settings.ProgramRecordsFile, Clock: deps.clock(), Log: log,
		Parse: func(raw []byte) (*natsgrant.ProgramRecords, error) {
			records, err := natsgrant.ParseProgramRecords(raw, services, natslayout.StoreAccountWords(), natsgrant.WithGoogleIssuer(settings.GoogleIssuer))
			if err != nil {
				return nil, err
			}
			deps.records = func() *natsgrant.ProgramRecords { return records }
			return records, fits(deps)
		},
	})
}

func latestOf(source *programrecords.Source) func() *natsgrant.ProgramRecords {
	return func() *natsgrant.ProgramRecords {
		records, _ := source.Current()
		return records
	}
}
