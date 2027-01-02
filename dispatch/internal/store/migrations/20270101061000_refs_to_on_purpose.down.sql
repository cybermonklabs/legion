-- Run by hand outside a transaction. The read that the index serves then takes longer.
drop index concurrently if exists refs_to_on_purpose;
