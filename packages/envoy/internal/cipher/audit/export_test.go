package audit

// RedactCommand is Redactor.Command with the redaction of one argument passed in, and
// RedactArgument that redaction, which is how a test counts the bytes the redaction is handed.
var RedactCommand, RedactArgument = redactCommand, redactArgument
