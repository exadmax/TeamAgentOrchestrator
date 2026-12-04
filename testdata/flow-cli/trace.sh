# Sourced by the two executable fixtures. Both client adapters put the prompt last.
set -eu
# Atomic acquisition catches overlapping fixture processes, including different clients.
if ! mkdir "$TRACE_DIR/active"; then
  touch "$TRACE_DIR/overlap"
  exit 3
fi
trap 'rmdir "$TRACE_DIR/active"' EXIT
for prompt do :; done
seq=$(wc -l < "$CALL_LOG")
trace="$TRACE_DIR/$((seq + 1))"
mkdir "$trace"
printf '%s' "$prompt" > "$trace/prompt"
pwd -P > "$trace/cwd"
printf '%s\n' "$@" > "$trace/argv"
