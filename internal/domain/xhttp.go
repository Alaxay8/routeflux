package domain

import (
	"encoding/json"
	"fmt"
	"net/url"
)

// ResolvedXHTTPSettings preserves imported settings and recovers legacy links.
func (n Node) ResolvedXHTTPSettings() (map[string]json.RawMessage, error) {
	settings := make(map[string]json.RawMessage)
	for key, value := range n.XHTTPSettings {
		settings[key] = append(json.RawMessage(nil), value...)
	}
	if len(n.XHTTPSettings) == 0 && n.RawQuery != "" {
		query, err := url.ParseQuery(n.RawQuery)
		if err != nil {
			return nil, fmt.Errorf("invalid XHTTP query parameters")
		}
		for _, key := range []string{"host", "path", "mode"} {
			if query.Has(key) {
				settings[key], _ = json.Marshal(query.Get(key))
			}
		}
		if query.Has("extra") {
			settings["extra"] = json.RawMessage(query.Get("extra"))
		}
		if query.Has("x_padding_bytes") {
			settings["xPaddingBytes"], _ = json.Marshal(query.Get("x_padding_bytes"))
		}
	}
	if extra, ok := settings["extra"]; ok {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(extra, &object); err != nil || object == nil {
			return nil, fmt.Errorf("XHTTP extra must be a valid JSON object")
		}
		// Xray uses the outer mode even when extra contains its own mode.
		if _, ok := settings["mode"]; !ok && len(n.XHTTPSettings) == 0 {
			if mode, ok := object["mode"]; ok {
				settings["mode"] = mode
			}
		}
		if padding, ok := settings["xPaddingBytes"]; ok && len(n.XHTTPSettings) == 0 {
			if _, exists := object["xPaddingBytes"]; !exists {
				object["xPaddingBytes"] = padding
				encoded, err := json.Marshal(object)
				if err != nil {
					return nil, fmt.Errorf("encode XHTTP extra: %w", err)
				}
				settings["extra"] = encoded
			}
		}
	}
	for key, value := range map[string]string{"host": n.Host, "path": n.Path} {
		if _, ok := settings[key]; !ok {
			settings[key], _ = json.Marshal(value)
		}
	}
	return settings, nil
}
