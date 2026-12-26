create table merge_bot_person_order_journal (
    repo text not null,
    ask_id uuid not null,
    answer_event_id bigint not null,
    number bigint not null,
    ordered_head text not null,
    choice text not null,
    followed boolean not null,
    reason text not null,
    covered_head text not null,
    observed_at timestamptz not null default now(),
    primary key (ask_id, answer_event_id)
);
