package audit

// ReasonConfigRejected marks a config file that failed validation. The server
// keeps serving the last known good version of that file and records this reason
// so an operator can find the broken edit.
const ReasonConfigRejected = "config_rejected"
