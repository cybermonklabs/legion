package documents

import (
	"bytes"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *Server) getBlockSchemaBytes(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(bytes.Replace(pmdoc.SchemaJSON(), []byte(`"conclusion"`), []byte(`"conclusiom"`), 1))
}
