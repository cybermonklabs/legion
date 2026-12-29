-- replaces: 20261028195714_doc_compaction_owed.up.sql sha256:276e01939b3d591692c8aaadd88bf98cda4d2d68c3f0a8009df421ded7382f52
-- replaces: 20261028195714_doc_compaction_owed.up.sql sha256:2187b1a40c5e13f7d67358da39fd2b62efa546f3d18b080bdfb2b4a42ef3d624
-- replaces: 20261028195714_doc_compaction_owed.up.sql sha256:8163b4f36b3bb5638b709a00de5616f687fe1aaeb1caf136059bf7db8931d918
-- replaces: 20261028195714_doc_compaction_owed.up.sql sha256:7916def235566b4436fcd41b8cabeed9f84ab4cccbe512326553f8126e1be0a5
create table doc_compaction_owed (
  artifact_id uuid primary key
);

insert into doc_compaction_owed (artifact_id)
select artifact_id from doc_updates group by artifact_id having count(*) > 1;
