alter table taskway_turn_ends add column capacity_refusal boolean;

create index taskway_turn_ends_capacity_received on taskway_turn_ends (capacity_refusal, recorded_at);
