package mcp

import (
	"encoding/json"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Result is tool output that is not a single JSON value: images, several
// content blocks, or prose. Return one from a Handler whose Out type is
// Result (or any).
type Result struct {
	content []sdk.Content
	isError bool
}

// Text is a result of plain text.
func Text(text string) Result {
	return Result{content: []sdk.Content{&sdk.TextContent{Text: text}}}
}

// Image is a result of one image, raw bytes and their MIME type.
func Image(data []byte, mimeType string) Result {
	return Result{content: []sdk.Content{&sdk.ImageContent{Data: data, MIMEType: mimeType}}}
}

// Resource is a result carrying a file, such as a PDF, as an embedded
// resource. uri names it (e.g. "file:///report.pdf").
func Resource(uri, mimeType string, data []byte) Result {
	return Result{content: []sdk.Content{&sdk.EmbeddedResource{Resource: &sdk.ResourceContents{URI: uri, MIMEType: mimeType, Blob: data}}}}
}

// With appends another block from a second result.
func (r Result) With(other Result) Result {
	r.content = append(r.content, other.content...)
	return r
}

// AsError marks the result as a tool error the agent should read and act on,
// as opposed to a failure of the protocol.
func (r Result) AsError() Result {
	r.isError = true
	return r
}

func (r Result) toSDK() *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: r.content, IsError: r.isError}
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }
