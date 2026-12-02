# trace-context-propagator-kit

Injects and extracts W3C Trace Context `traceparent`/`tracestate` headers on `net/http.Header` values.

```go
package main

import (
	"fmt"
	"net/http"

	tracecontext "trace_context_propagator_kit"
)

func main() {
	prop := tracecontext.New()

	// Server side: read the context the caller sent.
	incoming := http.Header{}
	incoming.Set(tracecontext.TraceParentHeader, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	sc, err := prop.Extract(incoming)
	if err != nil {
		fmt.Println("no usable context:", err)
		return
	}
	fmt.Println(sc.TraceID, sc.Sampled())

	// Client side: forward the context on the next hop.
	outgoing := http.Header{}
	if err := prop.Inject(outgoing, sc); err != nil {
		fmt.Println("cannot inject:", err)
		return
	}
	fmt.Println(outgoing.Get(tracecontext.TraceParentHeader))
}
```

## Why this exists

`net/http` gives you headers and nothing else. Distributed tracing needs one
convention for how a span's identity travels between processes, and the W3C
Trace Context Recommendation is that convention. The library keeps the
boundary small on purpose: it knows how to turn a `SpanContext` into the two
headers and how to turn those two headers back into a `SpanContext`. It does
not know about tracers, exporters, or sampling decisions, so it can be used
from a client, a server, or a test fixture without pulling in a tracing SDK.

The trade-off is strictness. `Extract` rejects a `traceparent` whose IDs are
not exactly 32 and 16 lowercase hex characters, and rejects `tracestate`
values that contain empty members or whitespace. A permissive parser would
forward more traffic, but it would also forward contexts that compare unequal
to the same context produced locally, which breaks parent/child linkage in a
way that is very hard to debug from the receiving side. A clear error at the
edge is cheaper than a broken trace.

## The awkward edge

Version handling. The Recommendation says a receiver that sees a version it
does not know should parse the header as if it were version `00` when the
version's first byte is `f`, and otherwise ignore the header. This library
implements exactly that: `00` is accepted, any `f?` version is accepted and
parsed with the version-`00` field layout, and anything else returns
`ErrInvalidTraceParent`. If you are writing a sender that needs to emit a
future version, you cannot do it through `Inject` — `FormatTraceParent` and
`Inject` always emit `00`. That is deliberate: emitting a version this
library does not itself understand would be a lie about what it can parse.

## Exported API

- `TraceParentHeader`, `TraceStateHeader` — the header names.
- `SpanContext` — `TraceID`, `SpanID`, `TraceFlags`, `TraceState`, `Remote`.
  `Sampled()` reports bit 0 of `TraceFlags`.
- `New() *Propagator` — a propagator; the zero value works too.
- `(*Propagator).Inject(http.Header, SpanContext) error` — writes `traceparent`, and `tracestate` when non-empty. An empty `TraceState` deletes any existing `tracestate` so a reused header cannot leak.
- `(*Propagator).Extract(http.Header) (SpanContext, error)` — reads both headers and sets `Remote`.
- `ParseTraceParent(string) (SpanContext, error)` and `FormatTraceParent(SpanContext) (string, error)` — the same conversion without an `http.Header`.
- Sentinel errors: `ErrNoTraceParent`, `ErrInvalidTraceParent`, `ErrInvalidTraceID`, `ErrInvalidSpanID`, `ErrInvalidFlags`, `ErrInvalidTraceState`.
