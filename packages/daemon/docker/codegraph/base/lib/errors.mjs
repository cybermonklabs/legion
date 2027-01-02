// A write whose generation precondition failed: another writer changed the object since it was read (HTTP 412).
export class PreconditionFailed extends Error {
  constructor(bucket, name, want) {
    super(`precondition failed: gs://${bucket}/${name} is not at generation ${want}`);
    this.name = "PreconditionFailed";
    this.status = 412;
  }
}
