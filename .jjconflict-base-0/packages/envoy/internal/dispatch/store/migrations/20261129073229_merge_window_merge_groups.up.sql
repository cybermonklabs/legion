-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:d2e78c6430c709004a5e51e15da634f7cfb774121f8a85dfc981e113d481cac4
-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:d6dc0691d204c7262d3168ad16c0a4d9492d4295abdb30d13bb38d6b998edd72
-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:06816dedcd68a43b86fceee13bc5e2180186a5a90b7a2f22b89e20bd63f0184c
-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:12d110551cb3b0b1c85b4f4c02797e2a5bc51706289162486685f2cb68493637
-- replaces: 20261129073229_merge_window_merge_groups.up.sql sha256:cd4ea4f715a74ee2ce39453adcbe84ce7ddbebcd92a692db5ad4d7a7844e3857
create table merge_window_merge_groups (
    repo text not null,
    head_sha text not null,
    head_ref text not null,
    base_sha text not null,
    received_at timestamptz not null default now(),
    destroyed_at timestamptz,
    primary key (repo, head_sha)
);

create trigger merge_window_notify_insert after insert on merge_window_merge_groups
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_update after update on merge_window_merge_groups
    referencing new table as changed for each statement execute function merge_window_notify();
create trigger merge_window_notify_delete after delete on merge_window_merge_groups
    referencing old table as changed for each statement execute function merge_window_notify();
