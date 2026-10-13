-- unmonitor_split_edition_parts on metadata_profiles: opt-out toggle for the
-- author-sync reconciliation that unmonitors a split-edition part ("The Eye
-- of the World, Part 1 of 2") once the whole book is already owned or
-- monitored under the same author. Defaults to 1 (on), unlike this table's
-- other opt-in filters: without it the fix this column backs would ship
-- inert for every existing install, leaving today's bug — split parts
-- created monitored and searched forever — unfixed until someone found the
-- checkbox. A profile that wants both halves kept separately searchable can
-- turn it off.
ALTER TABLE metadata_profiles ADD COLUMN unmonitor_split_edition_parts INTEGER NOT NULL DEFAULT 1;
