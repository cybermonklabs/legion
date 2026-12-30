-- replaces: 20261109022248_graph_projections.up.sql sha256:870edb5a8acea23e0b455493dd6dc3ce1bdf4c4f2782d1f8caef9512e72afacf
-- replaces: 20261109022248_graph_projections.up.sql sha256:ad10b6d521cad177bce4f98e7f04c200a834faef5c534986d8575d5d6f492711
-- replaces: 20261109022248_graph_projections.up.sql sha256:98451babdb5e2cdb83d303a23f1419fa34248d57294ed3573a2c859a0a75754f
-- replaces: 20261109022248_graph_projections.up.sql sha256:441c9a6780261df4ba14d03f01235db6471e81fd213ecfa5d4d769cb070b7b3e
set local lock_timeout = '500ms';

alter table document_blocks add column node_kind text, add column node_address text,
  add column parent_block_id text,
  add constraint document_blocks_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;

alter table block_refs add column node_kind text, add column node_address text,
  add constraint block_refs_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;

alter table comments add column node_kind text, add column node_address text,
  add constraint comments_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;
