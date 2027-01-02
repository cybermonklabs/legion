-- It carries no way back: the previous daemon's turn-end write leaves the new column null.
alter table taskway_turn_ends add column capacity_refusal boolean;
