# Sourced by the two executable fixtures. Both client adapters put the prompt last.
set -eu
for prompt do :; done
seq=$(wc -l < "$CALL_LOG")
trace="$TRACE_DIR/$((seq + 1))"
mkdir "$trace"
printf '%s' "$prompt" > "$trace/prompt"
pwd -P > "$trace/cwd"
printf '%s\n' "$@" > "$trace/argv"
