-- replaces: 20261115091510_doc_closed_edit_sources.up.sql sha256:23e51408c121d054d32a4c270fa2ff695510826f24f26f223837711feaf86c80
-- replaces: 20261115091510_doc_closed_edit_sources.up.sql sha256:3bf5f6f06bbaf9223e1af42049c15a535d30b7905c584b0477cc554f7d9ab353
-- replaces: 20261115091510_doc_closed_edit_sources.up.sql sha256:91cc8b11e49da64a1de5679a5204e221437523e057c9d510ed94fdb39201c569
create table doc_closed_edit_sources (
  artifact_id uuid primary key references artifacts(id) on delete cascade,
  last_actor jsonb not null
);
