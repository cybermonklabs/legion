package catchup

import (
	"errors"

	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/programrecords"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/program"
)

var errNoRecords = errors.New("the service has no program records")

func (s *Service) openRecords() (err error) {
	if s.settings.ProgramRecordsFile != "" {
		s.records, err = programrecords.Open(programrecords.Settings{
			Path: s.settings.ProgramRecordsFile, Parse: natsgrant.ParseRecordsOfPrograms, Clock: s.clock, Log: s.logger,
		})
	}
	return err
}

func (s *Service) recorded(session string) ([]string, error) {
	if !program.Named(session) {
		return []string{topics.EveryTopic}, nil
	}
	if s.records == nil {
		return nil, errNoRecords
	}
	records, unread := s.records.Current()
	return records.Program(session).Follow, unread
}
