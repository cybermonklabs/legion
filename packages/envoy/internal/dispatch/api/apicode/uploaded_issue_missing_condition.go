package apicode

// UploadedIssueMissing is an issue upload (POST /api/v2/issues/{key}/artifacts) whose issue does
// not exist when the upload reads it before taking its owner lock, answered NOT_FOUND.
var UploadedIssueMissing = Condition{"uploaded issue missing"}
