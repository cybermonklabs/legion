-- replaces: 20261110214252_issue_design_gates.up.sql sha256:7177437d6d78c81ab8bbbe7ae05ab0bc3c7b7da99453a725a739d0f71ee5ba97
-- replaces: 20261110214252_issue_design_gates.up.sql sha256:a82a83d31476a605225d743456731ba9eb69785fc53b2af437814891006a4f5e
-- replaces: 20261110214252_issue_design_gates.up.sql sha256:9345eee78985395d3ae91d55510e0aa40b97548ba704ebd7b9dcd61542f45bef
create table design_gates (
  issue text not null references issues(key) on delete cascade,
  step text not null check (step in ('decisions', 'criteria', 'spec')),
  artifact_id text not null,
  primary key (issue, step)
);

-- The advice reads the table by document, not by issue: `superseded_approval` asks which issues'
-- gates record the document it is writing about (api/write_advice.go, supersededApprovalGates),
-- and the primary key answers nothing about artifact_id. That read runs inside the advice's
-- savepoint under a 500 ms statement_timeout, where a scan of every gate row would cost the whole
-- gate clause the advice exists to print, so the one column that reader filters by holds an index
-- of its own. The table is new and empty, so the index is built with it.
create index design_gates_artifact_id_idx on design_gates (artifact_id);
