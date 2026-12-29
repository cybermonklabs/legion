-- replaces: 20261218084108_merge_bot_groups_waits.up.sql sha256:3417ee70f1e191abc250753086993f65158afe4f38747cf9be087599b661a818
-- replaces: 20261218084108_merge_bot_groups_waits.up.sql sha256:92bbbd1301ba12dfe24c6302129b078457070e2cc195c265909e1c582577acd1
alter table merge_bot_groups add column waits text not null default '';
