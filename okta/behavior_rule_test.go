package okta

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Okta returns radiusKilometers as a JSON number with a fraction (the built-in
// "New Geo-Location" behavior has "radiusKilometers": 20.0), so it can't be
// decoded as an integer.
func Test_Behavior_Rule_Anomalous_Location_Radius_Decodes(t *testing.T) {
	body := []byte(`{
		"id": "bhv1ah9rtfykyn5iG698",
		"name": "New Geo-Location",
		"type": "ANOMALOUS_LOCATION",
		"status": "ACTIVE",
		"settings": {
			"minEventsNeededForEvaluation": 0,
			"maxEventsUsedForEvaluation": 20,
			"granularity": "LAT_LONG",
			"radiusKilometers": 20.0
		}
	}`)

	var rule ListBehaviorDetectionRules200ResponseInner
	require.NoError(t, json.Unmarshal(body, &rule))
	require.NotNil(t, rule.BehaviorRuleAnomalousLocation)
	settings := rule.BehaviorRuleAnomalousLocation.GetSettings()
	assert.Equal(t, "LAT_LONG", settings.GetGranularity())
	assert.Equal(t, float32(20), settings.GetRadiusKilometers())

	var fractional BehaviorRuleSettingsAnomalousLocation
	require.NoError(t, json.Unmarshal([]byte(`{"granularity": "LAT_LONG", "radiusKilometers": 12.5}`), &fractional))
	assert.Equal(t, float32(12.5), fractional.GetRadiusKilometers())

	out, err := json.Marshal(settings)
	require.NoError(t, err)
	assert.Contains(t, string(out), `"radiusKilometers":20`)
}
