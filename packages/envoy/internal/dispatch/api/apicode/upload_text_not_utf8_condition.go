package apicode

// UploadTextNotUTF8 is an upload whose Markdown file holds a byte that is not UTF-8, or whose other
// file's Content-Type does, answered INVALID_UTF8.
var UploadTextNotUTF8 = Condition{"upload text not utf-8"}
