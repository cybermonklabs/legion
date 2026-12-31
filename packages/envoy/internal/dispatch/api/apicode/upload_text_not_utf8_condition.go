package apicode

// UploadTextNotUTF8 is an upload whose Markdown file holds a byte that is not UTF-8, or whose other
// file has a Content-Type that parses and holds one, answered INVALID_UTF8.
var UploadTextNotUTF8 = Condition{"upload text not utf-8"}
