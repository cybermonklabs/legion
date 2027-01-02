package documents

import (
	"errors"
	"net/http"
)

const (
	folderNameMax  = 200
	folderDepthMax = 8
)

func (s *Server) listFoldersV2(w http.ResponseWriter, r *http.Request)   { s.folderStub(w, r) }
func (s *Server) createFolderV2(w http.ResponseWriter, r *http.Request)  { s.folderStub(w, r) }
func (s *Server) patchFolderV2(w http.ResponseWriter, r *http.Request)   { s.folderStub(w, r) }
func (s *Server) deleteFolderV2(w http.ResponseWriter, r *http.Request)  { s.folderStub(w, r) }
func (s *Server) placeArtifactV2(w http.ResponseWriter, r *http.Request) { s.folderStub(w, r) }

func (s *Server) folderStub(w http.ResponseWriter, r *http.Request) {
	s.WriteHandlerError(w, r, errors.New("folders are not served yet"))
}
