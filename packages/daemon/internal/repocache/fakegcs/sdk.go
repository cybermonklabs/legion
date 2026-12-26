package fakegcs

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
)

type objectConditions struct {
	generation     precondition
	metageneration precondition
}

func decimal(value string) (int64, bool) {
	if value == "" {
		return 0, false
	}
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	return n, err == nil
}

func readObjectConditions(w http.ResponseWriter, query url.Values) (int64, objectConditions, bool) {
	var conditions objectConditions
	if name := unsupportedParameter(query, "ifGenerationNotMatch", "ifMetagenerationNotMatch"); name != "" {
		writeStorageError(w, http.StatusBadRequest, invalid("fakegcs does not implement the "+name+" parameter"))
		return 0, conditions, false
	}
	generation := int64(-1)
	for _, field := range []struct {
		name   string
		target *int64
		set    *bool
	}{
		{"generation", &generation, nil},
		{"ifGenerationMatch", &conditions.generation.generation, &conditions.generation.set},
		{"ifMetagenerationMatch", &conditions.metageneration.generation, &conditions.metageneration.set},
	} {
		values, exists := query[field.name]
		if !exists {
			continue
		}
		if len(values) != 1 {
			writeStorageError(w, http.StatusBadRequest, invalid("A request must name "+field.name+" once"))
			return 0, conditions, false
		}
		n, ok := decimal(values[0])
		if !ok || field.name == "generation" && n == 0 {
			writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("Invalid argument for %s: %q", field.name, values[0])))
			return 0, conditions, false
		}
		*field.target = n
		if field.set != nil {
			*field.set = true
		}
	}
	return generation, conditions, true
}

func objectReadStatus(o *object, generation int64, conditions objectConditions) int {
	if o == nil || generation >= 0 && o.generation != generation {
		return http.StatusNotFound
	}
	if !conditions.generation.holds(o) || conditions.metageneration.set && conditions.metageneration.generation != o.metageneration {
		return http.StatusPreconditionFailed
	}
	return http.StatusOK
}

func (s *Server) sdkMedia(w http.ResponseWriter, r *http.Request, bucket, name string) {
	query := r.URL.Query()
	if alt := query.Get("alt"); alt != "" && alt != "media" {
		writeStorageError(w, http.StatusBadRequest, invalid("A media read takes alt=media"))
		return
	}
	for header, parameter := range map[string]string{"X-Goog-If-Generation-Match": "ifGenerationMatch", "X-Goog-If-Metageneration-Match": "ifMetagenerationMatch"} {
		if value := r.Header.Get(header); value != "" {
			if query.Has(parameter) {
				writeStorageError(w, http.StatusBadRequest, invalid("A media read must not repeat "+parameter+" in a header"))
				return
			}
			query.Set(parameter, value)
		}
	}
	generation, conditions, ok := readObjectConditions(w, query)
	if !ok {
		return
	}
	s.mu.Lock()
	o := s.objects[objectKey{bucket, name}]
	status := objectReadStatus(o, generation, conditions)
	var f *os.File
	var err error
	if status == http.StatusOK {
		f, err = os.Open(o.path)
	}
	s.mu.Unlock()
	switch {
	case status == http.StatusNotFound:
		writeStorageError(w, status, noSuchObject(bucket, name))
		return
	case status == http.StatusPreconditionFailed:
		writeStorageError(w, status, conditionNotMet)
		return
	case err != nil:
		writeStorageError(w, http.StatusInternalServerError, storageErrorItem{Message: err.Error(), Reason: "backendError"})
		return
	}
	defer f.Close()
	if traced, ok := w.(*metadataResponse); ok {
		traced.request.event.ResponseGeneration = strconv.FormatInt(o.generation, 10)
	}
	header := w.Header()
	header.Set("Content-Type", o.contentType)
	header.Set("ETag", `"`+hex.EncodeToString(o.md5)+`"`)
	header.Set("X-Goog-Generation", strconv.FormatInt(o.generation, 10))
	header.Set("X-Goog-Metageneration", strconv.FormatInt(o.metageneration, 10))
	header.Set("X-Goog-Stored-Content-Length", strconv.FormatInt(o.size, 10))
	header.Set("X-Goog-Stored-Content-Encoding", "identity")
	header.Add("X-Goog-Hash", "crc32c="+encodeCRC32C(o.crc32c))
	header.Add("X-Goog-Hash", "md5="+base64.StdEncoding.EncodeToString(o.md5))
	http.ServeContent(w, r, "", o.updated, f)
}

func (s *Server) patch(w http.ResponseWriter, r *http.Request, bucket, name string) {
	generation, conditions, ok := readObjectConditions(w, r.URL.Query())
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	if !decodeObject(w, r, maxResourceBytes, &fields) {
		return
	}
	var metadata map[string]*string
	metadataSet := false
	for field, raw := range fields {
		switch field {
		case "bucket":
			var stated string
			if json.Unmarshal(raw, &stated) != nil || stated != bucket {
				writeStorageError(w, http.StatusBadRequest, invalid("The PATCH bucket must match its path"))
				return
			}
		case "metadata":
			metadataSet = true
			if err := json.Unmarshal(raw, &metadata); err != nil {
				writeStorageError(w, http.StatusBadRequest, invalid("metadata must hold string values or null"))
				return
			}
		default:
			writeStorageError(w, http.StatusBadRequest, invalid("fakegcs implements PATCH of metadata alone"))
			return
		}
	}
	s.mu.Lock()
	key := objectKey{bucket, name}
	old := s.objects[key]
	status := objectReadStatus(old, generation, conditions)
	var resource objectResource
	if status == http.StatusOK {
		updated := *old
		updated.metadata = maps.Clone(old.metadata)
		if metadataSet {
			if metadata == nil {
				updated.metadata = nil
			} else {
				if updated.metadata == nil {
					updated.metadata = make(map[string]string, len(metadata))
				}
				for key, value := range metadata {
					if value == nil {
						delete(updated.metadata, key)
					} else {
						updated.metadata[key] = *value
					}
				}
			}
		}
		updated.metageneration++
		updated.updated = s.now()
		if !updated.updated.After(old.updated.Add(time.Millisecond)) {
			updated.updated = old.updated.Add(time.Millisecond)
		}
		s.objects[key] = &updated
		resource = updated.resource()
	}
	s.mu.Unlock()
	switch status {
	case http.StatusNotFound:
		writeStorageError(w, status, noSuchObject(bucket, name))
	case http.StatusPreconditionFailed:
		writeStorageError(w, status, conditionNotMet)
	default:
		traceResource(w, resource)
		writeJSON(w, http.StatusOK, resource)
	}
}
