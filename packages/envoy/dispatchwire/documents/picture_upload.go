package documents

// PictureUpload is the part of the answer of an upload that a picture line names: the artifact,
// whose slug the line's address holds, and the version that the upload wrote.
type PictureUpload struct {
	Artifact ArtifactAddress      `json:"artifact"`
	Version  PictureUploadVersion `json:"version"`
}

// PictureUploadVersion is the version that an upload wrote.
type PictureUploadVersion struct {
	Number int `json:"number"`
}
