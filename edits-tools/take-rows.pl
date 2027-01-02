use strict; use warnings;
my ($log, $file) = @ARGV; my %new;
open my $in, '<', $log or die; while (<$in>) { next unless s/^\@\@recorded //; my ($name) = /^\{"name":"([^"]+)"/ or next; $new{$name} = $_ } close $in;
open $in, '<', $file or die; my @rows = <$in>; close $in; my $taken = 0;
for (@rows) { my ($name) = /^\{"name":"([^"]+)"/ or next; next unless $new{$name}; my ($text) = /,"asText":(\[[0-9,]*\])/; my $has = $new{$name} =~ /"asText"/; next if $text && !$has; $taken++ if $_ ne $new{$name}; $_ = $new{$name} }
open my $out, '>', $file or die; print $out @rows; close $out; print "taken $taken of ", scalar(keys %new), "\n";
