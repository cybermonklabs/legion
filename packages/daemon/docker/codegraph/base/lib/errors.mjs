// An error whose text the build prints (build.mjs buildReason): fixed words with the values the log rule allows, bucket
// and object names the tool made, generations, HTTP statuses, exit codes and counts, never a value that a caller, a
// record or a child process gave. diagnostic is that text: the message, or a shorter fixed form the thrower gives when
// its message holds more. The build prints any other error by its code or name (reason.mjs errorReason).
export class Diagnostic extends Error {
  constructor(message, diagnostic = message) {
    super(message);
    this.diagnostic = diagnostic;
  }
}

// A write whose generation precondition failed: another writer changed the object since it was read (HTTP 412).
export class PreconditionFailed extends Diagnostic {
  constructor(bucket, name, want) {
    super(`precondition failed: gs://${bucket}/${name} is not at generation ${want}`);
    this.name = "PreconditionFailed";
    this.status = 412;
  }
}
