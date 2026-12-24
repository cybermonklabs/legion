package apicode

// UploadTextNotUTF8 is an upload whose markdown file, or whose file's Content-Type, holds a byte that
// is not UTF-8, answered INVALID_UTF8.
var UploadTextNotUTF8 = Condition{"upload text not utf-8"}
